-- +goose Up
-- create "bridge_connections" table
CREATE TABLE "bridge_connections" (
  "id" text NOT NULL,
  "group" text NOT NULL,
  "source" text NOT NULL,
  "name" text NOT NULL DEFAULT '',
  "credentials_enc" bytea NULL,
  "config" jsonb NULL,
  "enabled" boolean NOT NULL DEFAULT false,
  "suspended" boolean NOT NULL DEFAULT false,
  "suspend_reason" text NULL,
  "suspend_remedy" text NULL,
  "access_mode" text NOT NULL DEFAULT 'mirror',
  "mirror_public" boolean NOT NULL DEFAULT false,
  "access_synced_at" timestamptz NULL,
  "locked_until" timestamptz NULL,
  "access_every" bigint NULL,
  "crawl_every" bigint NULL,
  "prune_every" bigint NULL,
  "last_access_at" timestamptz NULL,
  "last_crawl_at" timestamptz NULL,
  "last_prune_at" timestamptz NULL,
  "last_full_at" timestamptz NULL,
  "full_every" bigint NULL,
  "full_mapping_version" bigint NOT NULL DEFAULT 0,
  "created_at" timestamptz NULL,
  PRIMARY KEY ("id")
);
-- create index "idx_bridge_connections_group" to table: "bridge_connections"
CREATE INDEX "idx_bridge_connections_group" ON "bridge_connections" ("group");
-- create "bridge_failures" table
CREATE TABLE "bridge_failures" (
  "connection" text NOT NULL,
  "external_id" text NOT NULL,
  "reason" text NOT NULL DEFAULT '',
  "attempts" bigint NOT NULL DEFAULT 0,
  "last_tried_at" timestamptz NULL,
  PRIMARY KEY ("connection", "external_id")
);
-- create "bridge_grants" table
CREATE TABLE "bridge_grants" (
  "connection" text NOT NULL,
  "target" text NOT NULL,
  "member" text NOT NULL,
  "kind" text NOT NULL,
  PRIMARY KEY ("connection", "target", "member")
);
-- create index "idx_bridge_grants_member" to table: "bridge_grants"
CREATE INDEX "idx_bridge_grants_member" ON "bridge_grants" ("member");
-- create "bridge_items" table
CREATE TABLE "bridge_items" (
  "connection" text NOT NULL,
  "external_id" text NOT NULL,
  "collection" text NOT NULL,
  "space" text NOT NULL,
  "rkey" text NOT NULL,
  "content_hash" text NOT NULL DEFAULT '',
  "generation" bigint NOT NULL DEFAULT 0,
  PRIMARY KEY ("connection", "external_id", "collection")
);
-- create index "bridge_items_record" to table: "bridge_items"
CREATE UNIQUE INDEX "bridge_items_record" ON "bridge_items" ("space", "collection", "rkey");
-- create "bridge_roles" table
CREATE TABLE "bridge_roles" (
  "connection" text NOT NULL,
  "role_id" text NOT NULL,
  PRIMARY KEY ("connection", "role_id")
);
-- create "bridge_spaces" table
CREATE TABLE "bridge_spaces" (
  "connection" text NOT NULL,
  "key" text NOT NULL,
  "space" text NOT NULL,
  "policy_kind" text NOT NULL,
  "name" text NOT NULL DEFAULT '',
  "suspended" boolean NOT NULL DEFAULT false,
  "state" text NOT NULL,
  PRIMARY KEY ("connection", "key")
);
-- create index "idx_bridge_spaces_space" to table: "bridge_spaces"
CREATE UNIQUE INDEX "idx_bridge_spaces_space" ON "bridge_spaces" ("space");
-- create "bridge_state" table
CREATE TABLE "bridge_state" (
  "connection" text NOT NULL,
  "key" text NOT NULL,
  "value" bytea NULL,
  PRIMARY KEY ("connection", "key")
);
-- create "bridge_watches" table
CREATE TABLE "bridge_watches" (
  "connection" text NOT NULL,
  "principal" text NOT NULL,
  "tag" text NOT NULL,
  PRIMARY KEY ("connection", "principal", "tag")
);
-- create index "idx_bridge_watches_principal" to table: "bridge_watches"
CREATE INDEX "idx_bridge_watches_principal" ON "bridge_watches" ("principal");

-- +goose Down
-- reverse: create index "idx_bridge_watches_principal" to table: "bridge_watches"
DROP INDEX "idx_bridge_watches_principal";
-- reverse: create "bridge_watches" table
DROP TABLE "bridge_watches";
-- reverse: create "bridge_state" table
DROP TABLE "bridge_state";
-- reverse: create index "idx_bridge_spaces_space" to table: "bridge_spaces"
DROP INDEX "idx_bridge_spaces_space";
-- reverse: create "bridge_spaces" table
DROP TABLE "bridge_spaces";
-- reverse: create "bridge_roles" table
DROP TABLE "bridge_roles";
-- reverse: create index "bridge_items_record" to table: "bridge_items"
DROP INDEX "bridge_items_record";
-- reverse: create "bridge_items" table
DROP TABLE "bridge_items";
-- reverse: create index "idx_bridge_grants_member" to table: "bridge_grants"
DROP INDEX "idx_bridge_grants_member";
-- reverse: create "bridge_grants" table
DROP TABLE "bridge_grants";
-- reverse: create "bridge_failures" table
DROP TABLE "bridge_failures";
-- reverse: create index "idx_bridge_connections_group" to table: "bridge_connections"
DROP INDEX "idx_bridge_connections_group";
-- reverse: create "bridge_connections" table
DROP TABLE "bridge_connections";
