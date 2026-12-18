-- +goose Up
-- modify "mcp_servers" table
ALTER TABLE "mcp_servers" ADD COLUMN "provider" character varying(64) NOT NULL DEFAULT '';
-- create index "idx_mcp_servers_org_provider" to table: "mcp_servers"
CREATE UNIQUE INDEX "idx_mcp_servers_org_provider" ON "mcp_servers" ("org_did", "provider") WHERE ((provider)::text <> ''::text);

-- +goose Down
-- reverse: create index "idx_mcp_servers_org_provider" to table: "mcp_servers"
DROP INDEX "idx_mcp_servers_org_provider";
-- reverse: modify "mcp_servers" table
ALTER TABLE "mcp_servers" DROP COLUMN "provider";
