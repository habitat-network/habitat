-- +goose Up
-- create "space_repo_heads" table
CREATE TABLE "space_repo_heads" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "repo" text NOT NULL,
  "hash" bytea NULL,
  "rev" text NULL,
  "updated_at" timestamptz NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "repo")
);

-- +goose Down
-- reverse: create "space_repo_heads" table
DROP TABLE "space_repo_heads";
