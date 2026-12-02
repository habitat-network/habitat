-- +goose Up
-- create "space_repo_heads" table
CREATE TABLE `space_repo_heads` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `repo` text NULL,
  `hash` blob NULL,
  `rev` text NULL,
  `updated_at` datetime NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `repo`)
);

-- +goose Down
-- reverse: create "space_repo_heads" table
DROP TABLE `space_repo_heads`;
