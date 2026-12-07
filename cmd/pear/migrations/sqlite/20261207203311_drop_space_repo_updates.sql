-- +goose Up
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- drop "space_repo_updates" table
DROP TABLE `space_repo_updates`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: drop "space_repo_updates" table
CREATE TABLE `space_repo_updates` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `repo` text NULL,
  `rev` text NOT NULL,
  `data` blob NOT NULL,
  `ready_at` integer NOT NULL,
  `lease_until` integer NOT NULL,
  `expires_at` integer NOT NULL,
  `attempts` integer NOT NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `repo`)
);
CREATE INDEX `idx_space_repo_updates_expires_at` ON `space_repo_updates` (`expires_at`);
CREATE INDEX `idx_space_repo_updates_ready_at` ON `space_repo_updates` (`ready_at`);
