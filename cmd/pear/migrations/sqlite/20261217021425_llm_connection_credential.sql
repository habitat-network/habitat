-- +goose Up
-- add column "credential_id" to table: "llm_connections"
ALTER TABLE `llm_connections` ADD COLUMN `credential_id` text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: add column "credential_id" to table: "llm_connections"
ALTER TABLE `llm_connections` DROP COLUMN `credential_id`;
