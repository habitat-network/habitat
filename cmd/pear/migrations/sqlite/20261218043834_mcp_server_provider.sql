-- +goose Up
-- add column "provider" to table: "mcp_servers"
ALTER TABLE `mcp_servers` ADD COLUMN `provider` text NOT NULL DEFAULT '';
-- create index "idx_mcp_servers_org_provider" to table: "mcp_servers"
CREATE UNIQUE INDEX `idx_mcp_servers_org_provider` ON `mcp_servers` (`org_did`, `provider`) WHERE provider <> '';

-- +goose Down
-- reverse: create index "idx_mcp_servers_org_provider" to table: "mcp_servers"
DROP INDEX `idx_mcp_servers_org_provider`;
-- reverse: add column "provider" to table: "mcp_servers"
ALTER TABLE `mcp_servers` DROP COLUMN `provider`;
