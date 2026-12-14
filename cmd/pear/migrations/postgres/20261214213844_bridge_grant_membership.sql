-- +goose Up
-- modify "bridge_grants" table
ALTER TABLE "bridge_grants" ADD COLUMN "membership" text NOT NULL DEFAULT '';

-- +goose Down
-- reverse: modify "bridge_grants" table
ALTER TABLE "bridge_grants" DROP COLUMN "membership";
