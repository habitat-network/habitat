-- +goose Up
-- modify "bridge_connections" table
ALTER TABLE "bridge_connections" ADD COLUMN "suspend_epoch" bigint NOT NULL DEFAULT 0;

-- +goose Down
-- reverse: modify "bridge_connections" table
ALTER TABLE "bridge_connections" DROP COLUMN "suspend_epoch";
