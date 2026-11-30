-- +goose Up
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- create "new_spaces" table
CREATE TABLE `new_spaces` (
  `owner` text NULL,
  `type` text NULL,
  `skey` text NULL,
  `rev` text NULL,
  `policy` json NULL,
  `created_at` datetime NULL,
  PRIMARY KEY (`owner`, `type`, `skey`)
);
-- copy rows from old table "spaces" to new temporary table "new_spaces"
INSERT INTO `new_spaces` (`owner`, `type`, `skey`, `rev`, `policy`, `created_at`) SELECT `owner`, `type`, `skey`, `rev`, CAST(`policy` AS TEXT), `created_at` FROM `spaces`;
-- drop "spaces" table after copying rows
DROP TABLE `spaces`;
-- rename temporary table "new_spaces" to "spaces"
ALTER TABLE `new_spaces` RENAME TO `spaces`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: create "new_spaces" table
DROP TABLE `new_spaces`;
