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
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- create "new_deleted_spaces" table
CREATE TABLE `new_deleted_spaces` (
  `owner` text NULL,
  `type` text NULL,
  `skey` text NULL,
  `deleted_at` datetime NULL,
  PRIMARY KEY (`owner`, `type`, `skey`)
);
-- copy rows from old table "deleted_spaces" to new temporary table "new_deleted_spaces"
INSERT INTO `new_deleted_spaces` (`owner`, `type`, `skey`, `deleted_at`) SELECT `owner`, `type`, `skey`, `deleted_at` FROM `deleted_spaces`;
-- drop "deleted_spaces" table after copying rows
DROP TABLE `deleted_spaces`;
-- rename temporary table "new_deleted_spaces" to "deleted_spaces"
ALTER TABLE `new_deleted_spaces` RENAME TO `deleted_spaces`;
-- create "new_space_records" table
CREATE TABLE `new_space_records` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `repo` text NULL,
  `collection` text NULL,
  `rkey` text NULL,
  `value_json` json NULL,
  `rev` text NULL,
  `cid` text NULL,
  `created_at` datetime NULL,
  `updated_at` datetime NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `repo`, `collection`, `rkey`)
);
-- copy rows from old table "space_records" to new temporary table "new_space_records"
INSERT INTO `new_space_records` (`space_owner`, `space_type`, `space_skey`, `repo`, `collection`, `rkey`, `value_json`, `rev`, `cid`, `created_at`, `updated_at`) SELECT `space_owner`, `space_type`, `space_skey`, `repo`, `collection`, `rkey`, `value_json`, `rev`, `cid`, `created_at`, `updated_at` FROM `space_records`;
-- drop "space_records" table after copying rows
DROP TABLE `space_records`;
-- rename temporary table "new_space_records" to "space_records"
ALTER TABLE `new_space_records` RENAME TO `space_records`;
-- create "new_space_remote_records" table
CREATE TABLE `new_space_remote_records` (
  `space_owner` text NULL,
  `space_type` text NULL,
  `space_skey` text NULL,
  `repo` text NULL,
  `collection` text NULL,
  `rkey` text NULL,
  `value` blob NULL,
  `cid` text NULL,
  `rev` text NULL,
  `created_at` datetime NULL,
  `updated_at` datetime NULL,
  PRIMARY KEY (`space_owner`, `space_type`, `space_skey`, `repo`, `collection`, `rkey`)
);
-- copy rows from old table "space_remote_records" to new temporary table "new_space_remote_records"
INSERT INTO `new_space_remote_records` (`space_owner`, `space_type`, `space_skey`, `repo`, `collection`, `rkey`, `value`, `cid`, `rev`, `created_at`, `updated_at`) SELECT `space_owner`, `space_type`, `space_skey`, `repo`, `collection`, `rkey`, `value`, `cid`, `rev`, `created_at`, `updated_at` FROM `space_remote_records`;
-- drop "space_remote_records" table after copying rows
DROP TABLE `space_remote_records`;
-- rename temporary table "new_space_remote_records" to "space_remote_records"
ALTER TABLE `new_space_remote_records` RENAME TO `space_remote_records`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: create "new_space_remote_records" table
DROP TABLE `new_space_remote_records`;
-- reverse: create "new_space_records" table
DROP TABLE `new_space_records`;
-- reverse: create "new_deleted_spaces" table
DROP TABLE `new_deleted_spaces`;
