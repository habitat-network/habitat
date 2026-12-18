-- +goose Up
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- drop "credential_grants" table
DROP TABLE `credential_grants`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: drop "credential_grants" table
CREATE TABLE `credential_grants` (
  `connection_id` text NULL,
  `consumer` text NULL,
  `actions` json NULL,
  `granted_by` text NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`connection_id`, `consumer`)
);
