-- +goose Up
-- drop "credential_grants" table
DROP TABLE "credential_grants";

-- +goose Down
-- reverse: drop "credential_grants" table
CREATE TABLE "credential_grants" (
  "connection_id" character varying(36) NOT NULL,
  "consumer" character varying(255) NOT NULL,
  "actions" jsonb NULL,
  "granted_by" character varying(255) NOT NULL DEFAULT '',
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("connection_id", "consumer")
);
