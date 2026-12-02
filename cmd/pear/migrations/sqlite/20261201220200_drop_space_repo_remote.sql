-- +goose Up
-- add column to "space_repos" table
ALTER TABLE `space_repos` DROP COLUMN `remote`;

-- +goose Down
-- reverse: add column to "space_repos" table
ALTER TABLE `space_repos` ADD COLUMN `remote` numeric NULL;
