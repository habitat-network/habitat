-- +goose Up
-- drop index "idx_space_records_rev" from table: "space_records"
DROP INDEX "idx_space_records_rev";
-- create "space_ops" table
CREATE TABLE "space_ops" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "repo" text NOT NULL,
  "rev" text NOT NULL,
  "idx" bigint NOT NULL,
  "collection" text NULL,
  "rkey" text NULL,
  "cid" text NULL,
  "prev" text NULL,
  "created_at" timestamptz NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "repo", "rev", "idx")
);
-- start each repo's log with its records' latest writes, which is all the
-- records table kept of them: a deleted record is its delete. The records of
-- deleted spaces are left out, as their logs go with the space.
INSERT INTO "space_ops" ("space_owner", "space_type", "space_skey", "repo", "rev", "idx", "collection", "rkey", "cid", "prev", "created_at")
SELECT r."space_owner", r."space_type", r."space_skey", r."repo", r."rev", 0, r."collection", r."rkey",
  CASE WHEN r."deleted_at" IS NULL THEN r."cid" ELSE '' END,
  COALESCE(r."prev_cid", ''),
  COALESCE(r."deleted_at", r."updated_at")
FROM "space_records" r
WHERE r."rev" <> ''
  AND NOT EXISTS (
    SELECT 1 FROM "deleted_spaces" d
    WHERE d."owner" = r."space_owner" AND d."type" = r."space_type" AND d."skey" = r."space_skey"
  );

-- +goose Down
-- reverse: create "space_ops" table
DROP TABLE "space_ops";
-- reverse: drop index "idx_space_records_rev" from table: "space_records"
CREATE UNIQUE INDEX "idx_space_records_rev" ON "space_records" ("rev");
