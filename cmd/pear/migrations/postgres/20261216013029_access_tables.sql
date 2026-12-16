-- +goose Up
-- create "role_assignees" table
CREATE TABLE "role_assignees" (
  "group_did" text NOT NULL,
  "role" text NOT NULL,
  "member" text NOT NULL,
  PRIMARY KEY ("group_did", "role", "member")
);
-- create index "idx_role_assignees_member" to table: "role_assignees"
CREATE INDEX "idx_role_assignees_member" ON "role_assignees" ("member");
-- create "space_grants" table
CREATE TABLE "space_grants" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "access" text NOT NULL,
  "subject_kind" text NOT NULL,
  "subject" text NOT NULL,
  "subject_type" text NOT NULL,
  "subject_skey" text NOT NULL,
  "detail" text NOT NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "access", "subject_kind", "subject", "subject_type", "subject_skey", "detail")
);
-- create index "idx_space_grants_subject" to table: "space_grants"
CREATE INDEX "idx_space_grants_subject" ON "space_grants" ("subject_kind", "subject", "subject_type", "subject_skey", "detail");
-- create "space_write_blocks" table
CREATE TABLE "space_write_blocks" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "did" text NOT NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "did")
);

-- +goose Down
-- reverse: create "space_write_blocks" table
DROP TABLE "space_write_blocks";
-- reverse: create index "idx_space_grants_subject" to table: "space_grants"
DROP INDEX "idx_space_grants_subject";
-- reverse: create "space_grants" table
DROP TABLE "space_grants";
-- reverse: create index "idx_role_assignees_member" to table: "role_assignees"
DROP INDEX "idx_role_assignees_member";
-- reverse: create "role_assignees" table
DROP TABLE "role_assignees";
