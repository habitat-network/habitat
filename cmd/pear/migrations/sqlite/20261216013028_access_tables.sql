-- +goose Up
-- create "space_grants" table
CREATE TABLE `space_grants` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `access` text NULL,
  `subject_kind` text NULL,
  `subject` text NULL,
  `subject_type` text NULL,
  `subject_skey` text NULL,
  `detail` text NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `access`, `subject_kind`, `subject`, `subject_type`, `subject_skey`, `detail`)
);
-- create index "idx_space_grants_subject" to table: "space_grants"
CREATE INDEX `idx_space_grants_subject` ON `space_grants` (`subject_kind`, `subject`, `subject_type`, `subject_skey`, `detail`);
-- create "space_write_blocks" table
CREATE TABLE `space_write_blocks` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `did` text NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `did`)
);
-- create "role_assignees" table
CREATE TABLE `role_assignees` (
  `group_did` text NULL,
  `role` text NULL,
  `member` text NULL,
  PRIMARY KEY (`group_did`, `role`, `member`)
);
-- create index "idx_role_assignees_member" to table: "role_assignees"
CREATE INDEX `idx_role_assignees_member` ON `role_assignees` (`member`);

-- +goose Down
-- reverse: create index "idx_role_assignees_member" to table: "role_assignees"
DROP INDEX `idx_role_assignees_member`;
-- reverse: create "role_assignees" table
DROP TABLE `role_assignees`;
-- reverse: create "space_write_blocks" table
DROP TABLE `space_write_blocks`;
-- reverse: create index "idx_space_grants_subject" to table: "space_grants"
DROP INDEX `idx_space_grants_subject`;
-- reverse: create "space_grants" table
DROP TABLE `space_grants`;
