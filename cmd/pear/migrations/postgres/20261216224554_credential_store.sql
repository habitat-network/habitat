-- +goose Up
-- create "credential_connections" table
CREATE TABLE "credential_connections" (
  "id" character varying(36) NOT NULL,
  "org_did" character varying(255) NOT NULL,
  "member_did" character varying(255) NOT NULL DEFAULT '',
  "provider" character varying(64) NOT NULL,
  "integration_id" character varying(36) NOT NULL DEFAULT '',
  "name" character varying(255) NOT NULL,
  "params" jsonb NULL,
  "credential_enc" text NOT NULL DEFAULT '',
  "status" character varying(32) NOT NULL,
  "expires_at" timestamptz NULL,
  "secret_expires_at" timestamptz NULL,
  "last_used_at" timestamptz NULL,
  "last_refresh_error" text NOT NULL DEFAULT '',
  "refresh_failures" bigint NOT NULL DEFAULT 0,
  "lease_owner" text NOT NULL DEFAULT '',
  "lease_until" timestamptz NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
-- create index "idx_credential_connections_org" to table: "credential_connections"
CREATE INDEX "idx_credential_connections_org" ON "credential_connections" ("org_did");
-- create index "idx_credential_connections_owner_name" to table: "credential_connections"
CREATE UNIQUE INDEX "idx_credential_connections_owner_name" ON "credential_connections" ("org_did", "member_did", "name");
-- create "credential_events" table
CREATE TABLE "credential_events" (
  "id" character varying(36) NOT NULL,
  "at" timestamptz NOT NULL,
  "org_did" character varying(255) NOT NULL,
  "connection_id" character varying(36) NOT NULL DEFAULT '',
  "consumer" character varying(255) NOT NULL DEFAULT '',
  "actor_did" character varying(255) NOT NULL DEFAULT '',
  "action" character varying(64) NOT NULL,
  "outcome" character varying(64) NOT NULL,
  "method" character varying(16) NOT NULL DEFAULT '',
  "host" text NOT NULL DEFAULT '',
  "path" text NOT NULL DEFAULT '',
  "detail" text NOT NULL DEFAULT '',
  PRIMARY KEY ("id")
);
-- create index "idx_credential_events_at" to table: "credential_events"
CREATE INDEX "idx_credential_events_at" ON "credential_events" ("at");
-- create index "idx_credential_events_org" to table: "credential_events"
CREATE INDEX "idx_credential_events_org" ON "credential_events" ("org_did");
-- create "credential_grants" table
CREATE TABLE "credential_grants" (
  "connection_id" character varying(36) NOT NULL,
  "consumer" character varying(255) NOT NULL,
  "actions" jsonb NULL,
  "granted_by" character varying(255) NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("connection_id", "consumer")
);
-- create "credential_integrations" table
CREATE TABLE "credential_integrations" (
  "id" character varying(36) NOT NULL,
  "org_did" character varying(255) NOT NULL,
  "provider" character varying(64) NOT NULL,
  "name" character varying(255) NOT NULL,
  "client_id" text NOT NULL DEFAULT '',
  "scopes" jsonb NULL,
  "config" jsonb NULL,
  "secret_enc" text NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
-- create index "idx_credential_integrations_org_name" to table: "credential_integrations"
CREATE UNIQUE INDEX "idx_credential_integrations_org_name" ON "credential_integrations" ("org_did", "name");

-- +goose Down
-- reverse: create index "idx_credential_integrations_org_name" to table: "credential_integrations"
DROP INDEX "idx_credential_integrations_org_name";
-- reverse: create "credential_integrations" table
DROP TABLE "credential_integrations";
-- reverse: create "credential_grants" table
DROP TABLE "credential_grants";
-- reverse: create index "idx_credential_events_org" to table: "credential_events"
DROP INDEX "idx_credential_events_org";
-- reverse: create index "idx_credential_events_at" to table: "credential_events"
DROP INDEX "idx_credential_events_at";
-- reverse: create "credential_events" table
DROP TABLE "credential_events";
-- reverse: create index "idx_credential_connections_owner_name" to table: "credential_connections"
DROP INDEX "idx_credential_connections_owner_name";
-- reverse: create index "idx_credential_connections_org" to table: "credential_connections"
DROP INDEX "idx_credential_connections_org";
-- reverse: create "credential_connections" table
DROP TABLE "credential_connections";
