-- +goose Up
-- No data is carried over: mcp connections and OAuth mcp servers lose their
-- clients, which credential_integrations held and this migration drops.
DELETE FROM credential_connections WHERE provider = 'mcp';
DELETE FROM mcp_servers WHERE auth_type = 'oauth';
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- create "new_mcp_servers" table
CREATE TABLE `new_mcp_servers` (
  `org_did` text NULL,
  `name` text NULL,
  `description` text NOT NULL DEFAULT '',
  `url` text NOT NULL,
  `auth_type` text NOT NULL,
  `client_id` text NOT NULL DEFAULT '',
  `generation` text NOT NULL,
  `oauth_resource` text NOT NULL DEFAULT '',
  `oauth_issuer` text NOT NULL DEFAULT '',
  `oauth_auth_url` text NOT NULL DEFAULT '',
  `oauth_token_url` text NOT NULL DEFAULT '',
  `oauth_iss_parameter_supported` numeric NOT NULL DEFAULT false,
  `oauth_scopes` text NOT NULL DEFAULT '',
  `oauth_client_id` text NOT NULL DEFAULT '',
  `oauth_auth_style` integer NOT NULL DEFAULT 0,
  `oauth_client_secret_enc` text NOT NULL DEFAULT '',
  `created_at` datetime NOT NULL,
  `updated_at` datetime NOT NULL,
  PRIMARY KEY (`org_did`, `name`)
);
-- copy rows from old table "mcp_servers" to new temporary table "new_mcp_servers"
INSERT INTO `new_mcp_servers` (`org_did`, `name`, `description`, `url`, `auth_type`, `generation`, `oauth_resource`, `oauth_issuer`, `oauth_auth_url`, `oauth_token_url`, `oauth_iss_parameter_supported`, `oauth_scopes`, `oauth_client_id`, `oauth_auth_style`, `oauth_client_secret_enc`, `created_at`, `updated_at`) SELECT `org_did`, `name`, `description`, `url`, `auth_type`, `generation`, `oauth_resource`, `oauth_issuer`, `oauth_auth_url`, `oauth_token_url`, `oauth_iss_parameter_supported`, `oauth_scopes`, `oauth_client_id`, `oauth_auth_style`, `oauth_client_secret_enc`, `created_at`, `updated_at` FROM `mcp_servers`;
-- drop "mcp_servers" table after copying rows
DROP TABLE `mcp_servers`;
-- rename temporary table "new_mcp_servers" to "mcp_servers"
ALTER TABLE `new_mcp_servers` RENAME TO `mcp_servers`;
-- drop "credential_integrations" table
DROP TABLE `credential_integrations`;
-- create "new_credential_connections" table
CREATE TABLE `new_credential_connections` (
  `id` text NULL,
  `org_did` text NOT NULL,
  `member_did` text NOT NULL DEFAULT '',
  `provider` text NOT NULL,
  `client_id` text NOT NULL DEFAULT '',
  `name` text NOT NULL,
  `params` json NULL,
  `credential_enc` text NOT NULL DEFAULT '',
  `status` text NOT NULL,
  `expires_at` datetime NULL,
  `secret_expires_at` datetime NULL,
  `last_used_at` datetime NULL,
  `last_refresh_error` text NOT NULL DEFAULT '',
  `refresh_failures` integer NOT NULL DEFAULT 0,
  `refresh_retry_at` datetime NULL,
  `lease_owner` text NOT NULL DEFAULT '',
  `lease_until` datetime NULL,
  `created_at` datetime NOT NULL,
  `updated_at` datetime NOT NULL,
  PRIMARY KEY (`id`)
);
-- copy rows from old table "credential_connections" to new temporary table "new_credential_connections"
INSERT INTO `new_credential_connections` (`id`, `org_did`, `member_did`, `provider`, `name`, `params`, `credential_enc`, `status`, `expires_at`, `secret_expires_at`, `last_used_at`, `last_refresh_error`, `refresh_failures`, `refresh_retry_at`, `lease_owner`, `lease_until`, `created_at`, `updated_at`) SELECT `id`, `org_did`, `member_did`, `provider`, `name`, `params`, `credential_enc`, `status`, `expires_at`, `secret_expires_at`, `last_used_at`, `last_refresh_error`, `refresh_failures`, `refresh_retry_at`, `lease_owner`, `lease_until`, `created_at`, `updated_at` FROM `credential_connections`;
-- drop "credential_connections" table after copying rows
DROP TABLE `credential_connections`;
-- rename temporary table "new_credential_connections" to "credential_connections"
ALTER TABLE `new_credential_connections` RENAME TO `credential_connections`;
-- create index "idx_credential_connections_owner_name" to table: "credential_connections"
CREATE UNIQUE INDEX `idx_credential_connections_owner_name` ON `credential_connections` (`org_did`, `member_did`, `name`);
-- create index "idx_credential_connections_org" to table: "credential_connections"
CREATE INDEX `idx_credential_connections_org` ON `credential_connections` (`org_did`);
-- create "credential_clients" table
CREATE TABLE `credential_clients` (
  `id` text NULL,
  `org_did` text NOT NULL,
  `app` text NOT NULL,
  `name` text NOT NULL DEFAULT '',
  `client_id` text NOT NULL DEFAULT '',
  `secret_enc` text NOT NULL DEFAULT '',
  `config` json NULL,
  `created_at` datetime NOT NULL,
  `updated_at` datetime NOT NULL,
  PRIMARY KEY (`id`)
);
-- create index "idx_credential_clients_org_app_name" to table: "credential_clients"
CREATE UNIQUE INDEX `idx_credential_clients_org_app_name` ON `credential_clients` (`org_did`, `app`, `name`);
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: create index "idx_credential_clients_org_app_name" to table: "credential_clients"
DROP INDEX `idx_credential_clients_org_app_name`;
-- reverse: create "credential_clients" table
DROP TABLE `credential_clients`;
-- reverse: create index "idx_credential_connections_org" to table: "credential_connections"
DROP INDEX `idx_credential_connections_org`;
-- reverse: create index "idx_credential_connections_owner_name" to table: "credential_connections"
DROP INDEX `idx_credential_connections_owner_name`;
-- reverse: create "new_credential_connections" table
DROP TABLE `new_credential_connections`;
-- reverse: drop "credential_integrations" table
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
  `preset` text NOT NULL DEFAULT '',
  PRIMARY KEY (`id`)
);
CREATE UNIQUE INDEX `idx_credential_integrations_org_name` ON `credential_integrations` (`org_did`, `name`);
-- reverse: create "new_mcp_servers" table
DROP TABLE `new_mcp_servers`;
