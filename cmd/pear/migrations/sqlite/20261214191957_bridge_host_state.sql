-- +goose Up
-- create "bridge_connections" table
CREATE TABLE `bridge_connections` (
  `id` text NULL,
  `group` text NOT NULL,
  `source` text NOT NULL,
  `name` text NOT NULL DEFAULT '',
  `credentials_enc` blob NULL,
  `config` json NULL,
  `enabled` numeric NOT NULL DEFAULT false,
  `suspended` numeric NOT NULL DEFAULT false,
  `suspend_reason` text NULL,
  `suspend_remedy` text NULL,
  `access_mode` text NOT NULL DEFAULT 'mirror',
  `mirror_public` numeric NOT NULL DEFAULT false,
  `access_synced_at` datetime NULL,
  `locked_until` datetime NULL,
  `access_every` integer NULL,
  `crawl_every` integer NULL,
  `prune_every` integer NULL,
  `last_access_at` datetime NULL,
  `last_crawl_at` datetime NULL,
  `last_prune_at` datetime NULL,
  `last_full_at` datetime NULL,
  `full_every` integer NULL,
  `full_mapping_version` integer NOT NULL DEFAULT 0,
  `created_at` datetime NULL,
  PRIMARY KEY (`id`)
);
-- create index "idx_bridge_connections_group" to table: "bridge_connections"
CREATE INDEX `idx_bridge_connections_group` ON `bridge_connections` (`group`);
-- create "bridge_spaces" table
CREATE TABLE `bridge_spaces` (
  `connection` text NULL,
  `key` text NULL,
  `space` text NOT NULL,
  `policy_kind` text NOT NULL,
  `name` text NOT NULL DEFAULT '',
  `suspended` numeric NOT NULL DEFAULT false,
  `state` text NOT NULL,
  PRIMARY KEY (`connection`, `key`)
);
-- create index "idx_bridge_spaces_space" to table: "bridge_spaces"
CREATE UNIQUE INDEX `idx_bridge_spaces_space` ON `bridge_spaces` (`space`);
-- create "bridge_grants" table
CREATE TABLE `bridge_grants` (
  `connection` text NULL,
  `target` text NULL,
  `member` text NULL,
  `kind` text NOT NULL,
  PRIMARY KEY (`connection`, `target`, `member`)
);
-- create index "idx_bridge_grants_member" to table: "bridge_grants"
CREATE INDEX `idx_bridge_grants_member` ON `bridge_grants` (`member`);
-- create "bridge_roles" table
CREATE TABLE `bridge_roles` (
  `connection` text NULL,
  `role_id` text NULL,
  PRIMARY KEY (`connection`, `role_id`)
);
-- create "bridge_watches" table
CREATE TABLE `bridge_watches` (
  `connection` text NULL,
  `principal` text NULL,
  `tag` text NULL,
  PRIMARY KEY (`connection`, `principal`, `tag`)
);
-- create index "idx_bridge_watches_principal" to table: "bridge_watches"
CREATE INDEX `idx_bridge_watches_principal` ON `bridge_watches` (`principal`);
-- create "bridge_items" table
CREATE TABLE `bridge_items` (
  `connection` text NULL,
  `external_id` text NULL,
  `collection` text NULL,
  `space` text NOT NULL,
  `rkey` text NOT NULL,
  `content_hash` text NOT NULL DEFAULT '',
  `generation` integer NOT NULL DEFAULT 0,
  PRIMARY KEY (`connection`, `external_id`, `collection`)
);
-- create index "bridge_items_record" to table: "bridge_items"
CREATE UNIQUE INDEX `bridge_items_record` ON `bridge_items` (`space`, `collection`, `rkey`);
-- create "bridge_state" table
CREATE TABLE `bridge_state` (
  `connection` text NULL,
  `key` text NULL,
  `value` blob NULL,
  PRIMARY KEY (`connection`, `key`)
);
-- create "bridge_failures" table
CREATE TABLE `bridge_failures` (
  `connection` text NULL,
  `external_id` text NULL,
  `reason` text NOT NULL DEFAULT '',
  `attempts` integer NOT NULL DEFAULT 0,
  `last_tried_at` datetime NULL,
  PRIMARY KEY (`connection`, `external_id`)
);

-- +goose Down
-- reverse: create "bridge_failures" table
DROP TABLE `bridge_failures`;
-- reverse: create "bridge_state" table
DROP TABLE `bridge_state`;
-- reverse: create index "bridge_items_record" to table: "bridge_items"
DROP INDEX `bridge_items_record`;
-- reverse: create "bridge_items" table
DROP TABLE `bridge_items`;
-- reverse: create index "idx_bridge_watches_principal" to table: "bridge_watches"
DROP INDEX `idx_bridge_watches_principal`;
-- reverse: create "bridge_watches" table
DROP TABLE `bridge_watches`;
-- reverse: create "bridge_roles" table
DROP TABLE `bridge_roles`;
-- reverse: create index "idx_bridge_grants_member" to table: "bridge_grants"
DROP INDEX `idx_bridge_grants_member`;
-- reverse: create "bridge_grants" table
DROP TABLE `bridge_grants`;
-- reverse: create index "idx_bridge_spaces_space" to table: "bridge_spaces"
DROP INDEX `idx_bridge_spaces_space`;
-- reverse: create "bridge_spaces" table
DROP TABLE `bridge_spaces`;
-- reverse: create index "idx_bridge_connections_group" to table: "bridge_connections"
DROP INDEX `idx_bridge_connections_group`;
-- reverse: create "bridge_connections" table
DROP TABLE `bridge_connections`;
