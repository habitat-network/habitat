-- +goose Up
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- drop "registrations" table
DROP TABLE `registrations`;
-- drop "space_deleted_deliveries" table
DROP TABLE `space_deleted_deliveries`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: drop "space_deleted_deliveries" table
CREATE TABLE `space_deleted_deliveries` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `audience` text NULL,
  `endpoint` text NULL,
  `namespace` text NULL,
  `expires_at` datetime NULL,
  `attempts` integer NULL,
  `retry_at` integer NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `audience`)
);
CREATE INDEX `idx_space_deleted_deliveries_retry_at` ON `space_deleted_deliveries` (`retry_at`);
-- reverse: drop "registrations" table
CREATE TABLE `registrations` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `repo` text NULL,
  `audience` text NULL,
  `endpoint` text NULL,
  `namespace` text NULL DEFAULT 'network.habitat.space',
  `expires_at` datetime NULL,
  `created_at` datetime NULL,
  `updated_at` datetime NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `repo`, `audience`)
);
