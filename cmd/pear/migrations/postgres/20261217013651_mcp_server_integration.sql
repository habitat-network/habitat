-- +goose Up
-- modify "mcp_servers" table
ALTER TABLE "mcp_servers" ADD COLUMN "integration_id" character varying(64) NOT NULL DEFAULT '';

-- +goose Down
-- reverse: modify "mcp_servers" table
ALTER TABLE "mcp_servers" DROP COLUMN "integration_id";
