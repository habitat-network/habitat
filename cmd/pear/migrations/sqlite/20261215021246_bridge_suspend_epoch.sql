-- +goose Up
-- add column "suspend_epoch" to table: "bridge_connections"
ALTER TABLE `bridge_connections` ADD COLUMN `suspend_epoch` integer NOT NULL DEFAULT 0;

-- +goose Down
-- reverse: add column "suspend_epoch" to table: "bridge_connections"
ALTER TABLE `bridge_connections` DROP COLUMN `suspend_epoch`;
