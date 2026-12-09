-- +goose Up
-- a host from before the event table (20261208053827) or the oplog
-- (20261208051643) kept writing the old way while it was replaced. Bring
-- what it wrote into the logs before the columns it wrote go.
-- first, a space it deleted: its records, ops and events go, and its
-- deletion becomes an event, pending a seq
DELETE FROM "space_records" WHERE EXISTS (
  SELECT 1 FROM "deleted_spaces" d
  WHERE d."owner" = "space_records"."space_owner" AND d."type" = "space_records"."space_type" AND d."skey" = "space_records"."space_skey"
);
DELETE FROM "space_remote_records" WHERE EXISTS (
  SELECT 1 FROM "deleted_spaces" d
  WHERE d."owner" = "space_remote_records"."space_owner" AND d."type" = "space_remote_records"."space_type" AND d."skey" = "space_remote_records"."space_skey"
);
DELETE FROM "space_ops" WHERE EXISTS (
  SELECT 1 FROM "deleted_spaces" d
  WHERE d."owner" = "space_ops"."space_owner" AND d."type" = "space_ops"."space_type" AND d."skey" = "space_ops"."space_skey"
);
DELETE FROM "space_events" WHERE "kind" <> 'space_deleted' AND EXISTS (
  SELECT 1 FROM "deleted_spaces" d
  WHERE d."owner" = "space_events"."space_owner" AND d."type" = "space_events"."space_type" AND d."skey" = "space_events"."space_skey"
);
INSERT INTO "space_events" ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey", "seq", "rev", "idx", "operation", "cid", "time")
SELECT d."owner", d."type", d."skey", 'space_deleted', '', '', '', 0, '', 0, '', '', d."deleted_at"
FROM "deleted_spaces" d
WHERE NOT EXISTS (
    SELECT 1 FROM "space_events" e
    WHERE e."space_owner" = d."owner" AND e."space_type" = d."type" AND e."space_skey" = d."skey" AND e."kind" = 'space_deleted'
  );
-- then an op for each record whose latest write has none
INSERT INTO "space_ops" ("space_owner", "space_type", "space_skey", "repo", "rev", "idx", "collection", "rkey", "cid", "prev", "created_at")
SELECT r."space_owner", r."space_type", r."space_skey", r."repo", r."rev", 0, r."collection", r."rkey",
  CASE WHEN r."deleted_at" IS NULL THEN r."cid" ELSE '' END,
  COALESCE(r."prev_cid", ''),
  COALESCE(r."deleted_at", r."updated_at")
FROM "space_records" r
WHERE r."rev" <> ''
  AND NOT EXISTS (
    SELECT 1 FROM "space_ops" o
    WHERE o."space_owner" = r."space_owner" AND o."space_type" = r."space_type" AND o."space_skey" = r."space_skey"
      AND o."repo" = r."repo" AND o."rev" = r."rev"
  );
-- and an event, pending a seq, for each record written since its event
INSERT INTO "space_events" ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey", "seq", "rev", "idx", "operation", "cid", "time")
SELECT r."space_owner", r."space_type", r."space_skey", 'commit', r."repo", r."collection", r."rkey", 0, r."rev", 0,
  CASE WHEN r."deleted_at" IS NOT NULL THEN 'delete' WHEN COALESCE(r."prev_cid", '') = '' THEN 'create' ELSE 'update' END,
  CASE WHEN r."deleted_at" IS NULL THEN r."cid" ELSE '' END,
  COALESCE(r."deleted_at", r."updated_at")
FROM "space_records" r
WHERE true
ON CONFLICT ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey") DO UPDATE
SET "seq" = 0, "rev" = excluded."rev", "idx" = excluded."idx", "operation" = excluded."operation", "cid" = excluded."cid", "time" = excluded."time"
WHERE "space_events"."rev" < excluded."rev";
INSERT INTO "space_events" ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey", "seq", "rev", "idx", "operation", "cid", "time")
SELECT r."space_owner", r."space_type", r."space_skey", 'remote_commit', r."repo", r."collection", r."rkey", 0, r."rev", 0,
  CASE WHEN r."deleted_at" IS NOT NULL THEN 'delete' WHEN COALESCE(r."prev_cid", '') = '' THEN 'create' ELSE 'update' END,
  CASE WHEN r."deleted_at" IS NULL THEN r."cid" ELSE '' END,
  COALESCE(r."deleted_at", r."updated_at")
FROM "space_remote_records" r
WHERE true
ON CONFLICT ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey") DO UPDATE
SET "seq" = 0, "rev" = excluded."rev", "idx" = excluded."idx", "operation" = excluded."operation", "cid" = excluded."cid", "time" = excluded."time"
WHERE "space_events"."rev" < excluded."rev";
-- the record tables hold current state only: a deleted record's row goes
DELETE FROM "space_records" WHERE "deleted_at" IS NOT NULL;
DELETE FROM "space_remote_records" WHERE "deleted_at" IS NOT NULL;
-- modify "deleted_spaces" table
ALTER TABLE "deleted_spaces" DROP COLUMN "seq";
-- modify "space_records" table
ALTER TABLE "space_records" DROP COLUMN "prev_cid", DROP COLUMN "deleted_at", DROP COLUMN "seq";
-- modify "space_remote_records" table
ALTER TABLE "space_remote_records" DROP COLUMN "prev_cid", DROP COLUMN "seq", DROP COLUMN "deleted_at";

-- +goose Down
-- reverse: modify "space_remote_records" table
ALTER TABLE "space_remote_records" ADD COLUMN "deleted_at" timestamptz NULL, ADD COLUMN "seq" bigint NOT NULL DEFAULT 0, ADD COLUMN "prev_cid" text NULL;
-- reverse: modify "space_records" table
ALTER TABLE "space_records" ADD COLUMN "seq" bigint NOT NULL DEFAULT 0, ADD COLUMN "deleted_at" timestamptz NULL, ADD COLUMN "prev_cid" text NULL;
-- reverse: modify "deleted_spaces" table
ALTER TABLE "deleted_spaces" ADD COLUMN "seq" bigint NOT NULL DEFAULT 0;
