-- +goose Up
-- add column "enabled_at" to table: "bridge_connections"
ALTER TABLE `bridge_connections` ADD COLUMN `enabled_at` datetime NULL;

-- +goose Down
-- reverse: add column "enabled_at" to table: "bridge_connections"
ALTER TABLE `bridge_connections` DROP COLUMN `enabled_at`;
