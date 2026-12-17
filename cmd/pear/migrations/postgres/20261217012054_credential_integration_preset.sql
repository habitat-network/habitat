-- +goose Up
-- modify "credential_integrations" table
ALTER TABLE "credential_integrations" ADD COLUMN "preset" character varying(64) NOT NULL DEFAULT '';

-- +goose Down
-- reverse: modify "credential_integrations" table
ALTER TABLE "credential_integrations" DROP COLUMN "preset";
