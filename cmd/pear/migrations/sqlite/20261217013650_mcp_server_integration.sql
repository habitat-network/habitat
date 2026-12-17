-- +goose Up
-- add column "integration_id" to table: "mcp_servers"
ALTER TABLE `mcp_servers` ADD COLUMN `integration_id` text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: add column "integration_id" to table: "mcp_servers"
ALTER TABLE `mcp_servers` DROP COLUMN `integration_id`;
