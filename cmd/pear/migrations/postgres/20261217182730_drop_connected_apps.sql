-- +goose Up
-- drop "connected_apps" table
DROP TABLE "connected_apps";

-- +goose Down
-- reverse: drop "connected_apps" table
CREATE TABLE "connected_apps" (
  "subject" text NULL,
  "client_id" text NULL,
  "scopes" text NULL,
  "created_at" timestamptz NULL,
  "updated_at" timestamptz NULL
);
