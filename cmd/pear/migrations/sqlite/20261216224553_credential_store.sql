-- +goose Up
-- create "credential_integrations" table
CREATE TABLE `credential_integrations` (
  `id` text NULL,
  `org_did` text NOT NULL,
  `provider` text NOT NULL,
  `name` text NOT NULL,
  `client_id` text NOT NULL DEFAULT '',
  `scopes` json NULL,
  `config` json NULL,
  `secret_enc` text NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL,
  `updated_at` datetime NOT NULL,
  PRIMARY KEY (`id`)
);
-- create index "idx_credential_integrations_org_name" to table: "credential_integrations"
CREATE UNIQUE INDEX `idx_credential_integrations_org_name` ON `credential_integrations` (`org_did`, `name`);
-- create "credential_connections" table
CREATE TABLE `credential_connections` (
  `id` text NULL,
  `org_did` text NOT NULL,
  `member_did` text NOT NULL DEFAULT '',
  `provider` text NOT NULL,
  `integration_id` text NOT NULL DEFAULT '',
  `name` text NOT NULL,
  `params` json NULL,
  `credential_enc` text NOT NULL DEFAULT '',
  `status` text NOT NULL,
  `expires_at` datetime NULL,
  `secret_expires_at` datetime NULL,
  `last_used_at` datetime NULL,
  `last_refresh_error` text NOT NULL DEFAULT '',
  `refresh_failures` integer NOT NULL DEFAULT 0,
  `lease_owner` text NOT NULL DEFAULT '',
  `lease_until` datetime NULL,
  `created_at` datetime NOT NULL,
  `updated_at` datetime NOT NULL,
  PRIMARY KEY (`id`)
);
-- create index "idx_credential_connections_owner_name" to table: "credential_connections"
CREATE UNIQUE INDEX `idx_credential_connections_owner_name` ON `credential_connections` (`org_did`, `member_did`, `name`);
-- create index "idx_credential_connections_org" to table: "credential_connections"
CREATE INDEX `idx_credential_connections_org` ON `credential_connections` (`org_did`);
-- create "credential_grants" table
CREATE TABLE `credential_grants` (
  `connection_id` text NULL,
  `consumer` text NULL,
  `actions` json NULL,
  `granted_by` text NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`connection_id`, `consumer`)
);
-- create "credential_events" table
CREATE TABLE `credential_events` (
  `id` text NULL,
  `at` datetime NOT NULL,
  `org_did` text NOT NULL,
  `connection_id` text NOT NULL DEFAULT '',
  `consumer` text NOT NULL DEFAULT '',
  `actor_did` text NOT NULL DEFAULT '',
  `action` text NOT NULL,
  `outcome` text NOT NULL,
  `method` text NOT NULL DEFAULT '',
  `host` text NOT NULL DEFAULT '',
  `path` text NOT NULL DEFAULT '',
  `detail` text NOT NULL DEFAULT '',
  PRIMARY KEY (`id`)
);
-- create index "idx_credential_events_org" to table: "credential_events"
CREATE INDEX `idx_credential_events_org` ON `credential_events` (`org_did`);
-- create index "idx_credential_events_at" to table: "credential_events"
CREATE INDEX `idx_credential_events_at` ON `credential_events` (`at`);

-- +goose Down
-- reverse: create index "idx_credential_events_at" to table: "credential_events"
DROP INDEX `idx_credential_events_at`;
-- reverse: create index "idx_credential_events_org" to table: "credential_events"
DROP INDEX `idx_credential_events_org`;
-- reverse: create "credential_events" table
DROP TABLE `credential_events`;
-- reverse: create "credential_grants" table
DROP TABLE `credential_grants`;
-- reverse: create index "idx_credential_connections_org" to table: "credential_connections"
DROP INDEX `idx_credential_connections_org`;
-- reverse: create index "idx_credential_connections_owner_name" to table: "credential_connections"
DROP INDEX `idx_credential_connections_owner_name`;
-- reverse: create "credential_connections" table
DROP TABLE `credential_connections`;
-- reverse: create index "idx_credential_integrations_org_name" to table: "credential_integrations"
DROP INDEX `idx_credential_integrations_org_name`;
-- reverse: create "credential_integrations" table
DROP TABLE `credential_integrations`;
