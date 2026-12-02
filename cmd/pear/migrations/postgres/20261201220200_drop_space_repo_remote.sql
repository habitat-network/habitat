-- +goose Up
-- modify "space_repos" table
ALTER TABLE "space_repos" DROP COLUMN "remote";

-- +goose Down
-- reverse: modify "space_repos" table
ALTER TABLE "space_repos" ADD COLUMN "remote" boolean NULL;
