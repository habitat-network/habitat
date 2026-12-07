-- +goose Up
-- drop "space_repo_updates" table
DROP TABLE "space_repo_updates";

-- +goose Down
-- reverse: drop "space_repo_updates" table
CREATE TABLE "space_repo_updates" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "repo" text NOT NULL,
  "rev" text NOT NULL,
  "data" bytea NOT NULL,
  "ready_at" bigint NOT NULL,
  "lease_until" bigint NOT NULL,
  "expires_at" bigint NOT NULL,
  "attempts" bigint NOT NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "repo")
);
CREATE INDEX "idx_space_repo_updates_expires_at" ON "space_repo_updates" ("expires_at");
CREATE INDEX "idx_space_repo_updates_ready_at" ON "space_repo_updates" ("ready_at");
