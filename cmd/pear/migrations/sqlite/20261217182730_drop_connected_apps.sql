-- +goose Up
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- drop "connected_apps" table
DROP TABLE `connected_apps`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: drop "connected_apps" table
CREATE TABLE `connected_apps` (
  `subject` text NULL,
  `client_id` text NULL,
  `scopes` text NULL,
  `created_at` datetime NULL,
  `updated_at` datetime NULL
);
