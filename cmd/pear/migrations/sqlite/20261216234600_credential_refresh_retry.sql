-- +goose Up
-- add column "refresh_retry_at" to table: "credential_connections"
ALTER TABLE `credential_connections` ADD COLUMN `refresh_retry_at` datetime NULL;

-- +goose Down
-- reverse: add column "refresh_retry_at" to table: "credential_connections"
ALTER TABLE `credential_connections` DROP COLUMN `refresh_retry_at`;
