-- +goose Up
-- modify "bridge_connections" table
ALTER TABLE "bridge_connections" ADD COLUMN "enabled_at" timestamptz NULL;

-- +goose Down
-- reverse: modify "bridge_connections" table
ALTER TABLE "bridge_connections" DROP COLUMN "enabled_at";
