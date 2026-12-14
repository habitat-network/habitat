-- +goose Up
-- create "space_events" table
CREATE TABLE "space_events" (
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  "kind" text NOT NULL,
  "repo" text NOT NULL,
  "collection" text NOT NULL,
  "rkey" text NOT NULL,
  "seq" bigint NOT NULL DEFAULT 0,
  "rev" text NULL,
  "idx" bigint NULL,
  "operation" text NULL,
  "cid" text NULL,
  "time" timestamptz NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey")
);
-- create index "idx_space_events_seq" to table: "space_events"
CREATE INDEX "idx_space_events_seq" ON "space_events" ("seq");
-- move the event log into its table, each event at the seq it has, so
-- subscribers' cursors hold: every record's latest write, a soft-deleted
-- record's as its delete
INSERT INTO "space_events" ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey", "seq", "rev", "idx", "operation", "cid", "time")
SELECT r."space_owner", r."space_type", r."space_skey", 'commit', r."repo", r."collection", r."rkey", r."seq", r."rev", 0,
  CASE WHEN r."deleted_at" IS NOT NULL THEN 'delete' WHEN COALESCE(r."prev_cid", '') = '' THEN 'create' ELSE 'update' END,
  CASE WHEN r."deleted_at" IS NULL THEN r."cid" ELSE '' END,
  COALESCE(r."deleted_at", r."updated_at")
FROM "space_records" r
WHERE NOT EXISTS (
    SELECT 1 FROM "deleted_spaces" d
    WHERE d."owner" = r."space_owner" AND d."type" = r."space_type" AND d."skey" = r."space_skey"
  );
-- the same for the records fetched from external writers
INSERT INTO "space_events" ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey", "seq", "rev", "idx", "operation", "cid", "time")
SELECT r."space_owner", r."space_type", r."space_skey", 'remote_commit', r."repo", r."collection", r."rkey", r."seq", r."rev", 0,
  CASE WHEN r."deleted_at" IS NOT NULL THEN 'delete' WHEN COALESCE(r."prev_cid", '') = '' THEN 'create' ELSE 'update' END,
  CASE WHEN r."deleted_at" IS NULL THEN r."cid" ELSE '' END,
  COALESCE(r."deleted_at", r."updated_at")
FROM "space_remote_records" r
WHERE NOT EXISTS (
    SELECT 1 FROM "deleted_spaces" d
    WHERE d."owner" = r."space_owner" AND d."type" = r."space_type" AND d."skey" = r."space_skey"
  );
-- and each deleted space's deletion, which supersedes its records' events
INSERT INTO "space_events" ("space_owner", "space_type", "space_skey", "kind", "repo", "collection", "rkey", "seq", "rev", "idx", "operation", "cid", "time")
SELECT d."owner", d."type", d."skey", 'space_deleted', '', '', '', d."seq", '', 0, '', '', d."deleted_at"
FROM "deleted_spaces" d;

-- +goose Down
-- reverse: create index "idx_space_events_seq" to table: "space_events"
DROP INDEX "idx_space_events_seq";
-- reverse: create "space_events" table
DROP TABLE "space_events";
