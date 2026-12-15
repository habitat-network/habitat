-- +goose Up
-- create "bridge_coverage" table
CREATE TABLE `bridge_coverage` (
  `connection` text NULL,
  `kind` text NULL,
  `name` text NULL,
  `reason` text NOT NULL DEFAULT '',
  `pass` text NOT NULL DEFAULT '',
  `run_id` text NOT NULL DEFAULT '',
  `first_seen` datetime NULL,
  `last_seen` datetime NULL,
  PRIMARY KEY (`connection`, `kind`, `name`)
);

-- +goose Down
-- reverse: create "bridge_coverage" table
DROP TABLE `bridge_coverage`;
