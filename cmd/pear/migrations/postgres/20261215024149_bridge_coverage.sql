-- +goose Up
-- create "bridge_coverage" table
CREATE TABLE "bridge_coverage" (
  "connection" text NOT NULL,
  "kind" text NOT NULL,
  "name" text NOT NULL,
  "reason" text NOT NULL DEFAULT '',
  "pass" text NOT NULL DEFAULT '',
  "run_id" text NOT NULL DEFAULT '',
  "first_seen" timestamptz NULL,
  "last_seen" timestamptz NULL,
  PRIMARY KEY ("connection", "kind", "name")
);

-- +goose Down
-- reverse: create "bridge_coverage" table
DROP TABLE "bridge_coverage";
