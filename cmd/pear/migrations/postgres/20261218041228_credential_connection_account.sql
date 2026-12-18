-- +goose Up
-- modify "credential_connections" table
ALTER TABLE "credential_connections" ADD COLUMN "account" text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: modify "credential_connections" table
ALTER TABLE "credential_connections" DROP COLUMN "account";
