-- +goose Up
-- drop "invite_rows" table
DROP TABLE "invite_rows";

-- +goose Down
-- reverse: drop "invite_rows" table
CREATE TABLE "invite_rows" (
  "id" text NOT NULL,
  "org_id" text NOT NULL,
  "invitee" text NOT NULL,
  "roles" text NOT NULL,
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
CREATE UNIQUE INDEX "idx_invite_org_invitee" ON "invite_rows" ("org_id", "invitee");
