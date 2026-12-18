-- +goose Up
-- No data is carried over: mcp connections and OAuth mcp servers lose their
-- clients, which credential_integrations held and this migration drops.
DELETE FROM credential_connections WHERE provider = 'mcp';
DELETE FROM mcp_servers WHERE auth_type = 'oauth';
-- modify "credential_connections" table
ALTER TABLE "credential_connections" DROP COLUMN "integration_id", ADD COLUMN "client_id" character varying(36) NOT NULL DEFAULT '';
-- modify "mcp_servers" table
ALTER TABLE "mcp_servers" DROP COLUMN "integration_id", ADD COLUMN "client_id" character varying(64) NOT NULL DEFAULT '';
-- create "credential_clients" table
CREATE TABLE "credential_clients" (
  "id" character varying(36) NOT NULL,
  "org_did" character varying(255) NOT NULL,
  "app" character varying(64) NOT NULL,
  "name" character varying(255) NOT NULL DEFAULT '',
  "client_id" text NOT NULL DEFAULT '',
  "secret_enc" text NOT NULL DEFAULT '',
  "config" jsonb NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
-- create index "idx_credential_clients_org_app_name" to table: "credential_clients"
CREATE UNIQUE INDEX "idx_credential_clients_org_app_name" ON "credential_clients" ("org_did", "app", "name");
-- drop "credential_integrations" table
DROP TABLE "credential_integrations";

-- +goose Down
-- reverse: drop "credential_integrations" table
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
  "preset" character varying(64) NOT NULL DEFAULT '',
  PRIMARY KEY ("id")
);
CREATE UNIQUE INDEX "idx_credential_integrations_org_name" ON "credential_integrations" ("org_did", "name");
-- reverse: create index "idx_credential_clients_org_app_name" to table: "credential_clients"
DROP INDEX "idx_credential_clients_org_app_name";
-- reverse: create "credential_clients" table
DROP TABLE "credential_clients";
-- reverse: modify "mcp_servers" table
ALTER TABLE "mcp_servers" DROP COLUMN "client_id", ADD COLUMN "integration_id" character varying(64) NOT NULL DEFAULT '';
-- reverse: modify "credential_connections" table
ALTER TABLE "credential_connections" DROP COLUMN "client_id", ADD COLUMN "integration_id" character varying(36) NOT NULL DEFAULT '';
