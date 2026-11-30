-- +goose Up
-- create "memberspace_members" table
CREATE TABLE "memberspace_members" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "did" text NOT NULL,
  "read" boolean NULL,
  "write" boolean NULL,
  "created_at" timestamptz NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "did")
);

-- +goose Down
-- reverse: create "memberspace_members" table
DROP TABLE "memberspace_members";
