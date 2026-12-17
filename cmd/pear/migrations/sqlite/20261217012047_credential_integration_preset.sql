-- +goose Up
-- add column "preset" to table: "credential_integrations"
ALTER TABLE `credential_integrations` ADD COLUMN `preset` text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: add column "preset" to table: "credential_integrations"
ALTER TABLE `credential_integrations` DROP COLUMN `preset`;
