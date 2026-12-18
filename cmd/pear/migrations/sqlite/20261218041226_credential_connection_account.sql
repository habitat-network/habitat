-- +goose Up
-- add column "account" to table: "credential_connections"
ALTER TABLE `credential_connections` ADD COLUMN `account` text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: add column "account" to table: "credential_connections"
ALTER TABLE `credential_connections` DROP COLUMN `account`;
