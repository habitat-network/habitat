-- +goose Up
-- add column "membership" to table: "bridge_grants"
ALTER TABLE `bridge_grants` ADD COLUMN `membership` text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: add column "membership" to table: "bridge_grants"
ALTER TABLE `bridge_grants` DROP COLUMN `membership`;
