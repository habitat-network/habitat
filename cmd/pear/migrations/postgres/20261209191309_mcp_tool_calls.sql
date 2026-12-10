-- +goose Up
-- create "mcp_tool_calls" table
CREATE TABLE "mcp_tool_calls" (
  "id" bigserial NOT NULL,
  "org" character varying(255) NOT NULL,
  "called_at" timestamptz NOT NULL,
  "actor" character varying(255) NOT NULL,
  "authorizer" character varying(255) NOT NULL DEFAULT '',
  "client_id" text NOT NULL DEFAULT '',
  "client_name" text NOT NULL DEFAULT '',
  "client_version" text NOT NULL DEFAULT '',
  "session_id" text NOT NULL DEFAULT '',
  "tool" text NOT NULL,
  "server" character varying(64) NOT NULL DEFAULT '',
  "server_tool" text NOT NULL DEFAULT '',
  "arguments" text NOT NULL DEFAULT '',
  "arguments_truncated" boolean NOT NULL DEFAULT false,
  "outcome" character varying(16) NOT NULL,
  "error" text NOT NULL DEFAULT '',
  "duration_ms" bigint NOT NULL,
  "result_bytes" bigint NOT NULL DEFAULT 0,
  PRIMARY KEY ("id")
);
-- create index "idx_mcp_tool_calls_org_actor_id" to table: "mcp_tool_calls"
CREATE INDEX "idx_mcp_tool_calls_org_actor_id" ON "mcp_tool_calls" ("org", "actor", "id");
-- create index "idx_mcp_tool_calls_org_id" to table: "mcp_tool_calls"
CREATE INDEX "idx_mcp_tool_calls_org_id" ON "mcp_tool_calls" ("org", "id");

-- +goose Down
-- reverse: create index "idx_mcp_tool_calls_org_id" to table: "mcp_tool_calls"
DROP INDEX "idx_mcp_tool_calls_org_id";
-- reverse: create index "idx_mcp_tool_calls_org_actor_id" to table: "mcp_tool_calls"
DROP INDEX "idx_mcp_tool_calls_org_actor_id";
-- reverse: create "mcp_tool_calls" table
DROP TABLE "mcp_tool_calls";
