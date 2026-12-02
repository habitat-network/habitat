-- +goose Up
-- drop "registrations" table
DROP TABLE "registrations";
-- drop "space_deleted_deliveries" table
DROP TABLE "space_deleted_deliveries";

-- +goose Down
-- reverse: drop "space_deleted_deliveries" table
CREATE TABLE "space_deleted_deliveries" (
  "audience" text NOT NULL,
  "endpoint" text NULL,
  "namespace" text NULL,
  "expires_at" timestamptz NULL,
  "attempts" bigint NULL,
  "retry_at" bigint NULL,
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "audience")
);
CREATE INDEX "idx_space_deleted_deliveries_retry_at" ON "space_deleted_deliveries" ("retry_at");
-- reverse: drop "registrations" table
CREATE TABLE "registrations" (
  "repo" text NOT NULL,
  "endpoint" text NULL,
  "expires_at" timestamptz NULL,
  "created_at" timestamptz NULL,
  "updated_at" timestamptz NULL,
  "audience" text NOT NULL,
  "namespace" text NULL DEFAULT 'network.habitat.space',
  "space_owner" text NOT NULL,
  "space_type" text NOT NULL,
  "space_skey" text NOT NULL,
  PRIMARY KEY ("space_owner", "space_type", "space_skey", "repo", "audience")
);
