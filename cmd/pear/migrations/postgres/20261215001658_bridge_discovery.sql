-- +goose Up
-- create index "bridge_grants_member_target" to table: "bridge_grants"
CREATE INDEX "bridge_grants_member_target" ON "bridge_grants" ("member", "target");
-- modify "bridge_spaces" table
ALTER TABLE "bridge_spaces" ADD COLUMN "url" text NOT NULL DEFAULT '', ADD COLUMN "public_read" boolean NOT NULL DEFAULT false;
-- create index "bridge_spaces_policy" to table: "bridge_spaces"
CREATE INDEX "bridge_spaces_policy" ON "bridge_spaces" ("connection", "policy_kind", "space");
-- create index "bridge_spaces_public" to table: "bridge_spaces"
CREATE INDEX "bridge_spaces_public" ON "bridge_spaces" ("connection", "public_read", "space");
-- create "bridge_space_roles" table
CREATE TABLE "bridge_space_roles" (
  "space" text NOT NULL,
  "role_id" text NOT NULL,
  "group" text NOT NULL,
  PRIMARY KEY ("space", "role_id")
);
-- create index "bridge_space_roles_role" to table: "bridge_space_roles"
CREATE INDEX "bridge_space_roles_role" ON "bridge_space_roles" ("group", "role_id", "space");

-- +goose Down
-- reverse: create index "bridge_space_roles_role" to table: "bridge_space_roles"
DROP INDEX "bridge_space_roles_role";
-- reverse: create "bridge_space_roles" table
DROP TABLE "bridge_space_roles";
-- reverse: create index "bridge_spaces_public" to table: "bridge_spaces"
DROP INDEX "bridge_spaces_public";
-- reverse: create index "bridge_spaces_policy" to table: "bridge_spaces"
DROP INDEX "bridge_spaces_policy";
-- reverse: modify "bridge_spaces" table
ALTER TABLE "bridge_spaces" DROP COLUMN "public_read", DROP COLUMN "url";
-- reverse: create index "bridge_grants_member_target" to table: "bridge_grants"
DROP INDEX "bridge_grants_member_target";
