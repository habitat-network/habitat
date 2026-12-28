-- +goose Up
-- add column "shared" to table: "credential_connections"
ALTER TABLE `credential_connections` ADD COLUMN `shared` numeric NOT NULL DEFAULT false;

-- +goose Down
-- reverse: add column "shared" to table: "credential_connections"
ALTER TABLE `credential_connections` DROP COLUMN `shared`;
