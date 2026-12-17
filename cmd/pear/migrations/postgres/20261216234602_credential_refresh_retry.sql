-- +goose Up
-- modify "credential_connections" table
ALTER TABLE "credential_connections" ADD COLUMN "refresh_retry_at" timestamptz NULL;

-- +goose Down
-- reverse: modify "credential_connections" table
ALTER TABLE "credential_connections" DROP COLUMN "refresh_retry_at";
