-- +goose Up
-- modify "credential_connections" table
ALTER TABLE "credential_connections" ADD COLUMN "shared" boolean NOT NULL DEFAULT false;

-- +goose Down
-- reverse: modify "credential_connections" table
ALTER TABLE "credential_connections" DROP COLUMN "shared";
