-- +goose Up
-- modify "llm_connections" table
ALTER TABLE "llm_connections" ADD COLUMN "credential_id" character varying(64) NOT NULL DEFAULT '';

-- +goose Down
-- reverse: modify "llm_connections" table
ALTER TABLE "llm_connections" DROP COLUMN "credential_id";
