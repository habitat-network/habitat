-- +goose Up
-- create "memberspace_members" table
CREATE TABLE `memberspace_members` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `did` text NULL,
  `read` numeric NULL,
  `write` numeric NULL,
  `created_at` datetime NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `did`)
);

-- +goose Down
-- reverse: create "memberspace_members" table
DROP TABLE `memberspace_members`;
