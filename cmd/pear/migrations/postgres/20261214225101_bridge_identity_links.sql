-- +goose Up
-- create "identity_links" table
CREATE TABLE "identity_links" (
  "group" text NOT NULL,
  "rkey" text NOT NULL,
  "kind" text NOT NULL,
  "source" text NOT NULL DEFAULT '',
  "value" text NOT NULL,
  "did" text NOT NULL,
  "method" text NOT NULL,
  "issuer" text NOT NULL DEFAULT '',
  "at" timestamptz NOT NULL,
  PRIMARY KEY ("group", "rkey")
);
-- create index "identity_links_principal" to table: "identity_links"
CREATE UNIQUE INDEX "identity_links_principal" ON "identity_links" ("group", "kind", "source", "value");
-- create index "identity_links_subject" to table: "identity_links"
CREATE INDEX "identity_links_subject" ON "identity_links" ("group", "did");

-- +goose Down
-- reverse: create index "identity_links_subject" to table: "identity_links"
DROP INDEX "identity_links_subject";
-- reverse: create index "identity_links_principal" to table: "identity_links"
DROP INDEX "identity_links_principal";
-- reverse: create "identity_links" table
DROP TABLE "identity_links";
