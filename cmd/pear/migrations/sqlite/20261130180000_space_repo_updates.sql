-- +goose Up
-- create "space_repo_updates" table
CREATE TABLE `space_repo_updates` (
  `space_owner` text NOT NULL,
  `space_type` text NOT NULL,
  `space_skey` text NOT NULL,
  `repo` text NOT NULL,
  `rev` text NOT NULL,
  `data` blob NOT NULL,
  `ready_at` integer NOT NULL,
  `lease_until` integer NOT NULL,
  `expires_at` integer NOT NULL,
  `attempts` integer NOT NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `repo`)
);
-- create index "idx_space_repo_updates_expires_at" to table: "space_repo_updates"
CREATE INDEX `idx_space_repo_updates_expires_at` ON `space_repo_updates` (`expires_at`);
-- create index "idx_space_repo_updates_ready_at" to table: "space_repo_updates"
CREATE INDEX `idx_space_repo_updates_ready_at` ON `space_repo_updates` (`ready_at`);

-- +goose Down
-- reverse: create index "idx_space_repo_updates_ready_at" to table: "space_repo_updates"
DROP INDEX `idx_space_repo_updates_ready_at`;
-- reverse: create index "idx_space_repo_updates_expires_at" to table: "space_repo_updates"
DROP INDEX `idx_space_repo_updates_expires_at`;
-- reverse: create "space_repo_updates" table
DROP TABLE `space_repo_updates`;
