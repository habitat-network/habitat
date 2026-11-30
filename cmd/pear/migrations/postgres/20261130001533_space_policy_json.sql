-- +goose Up
-- modify "spaces" table: the policy is stored as JSON
ALTER TABLE "spaces" ALTER COLUMN "policy" TYPE jsonb USING convert_from("policy", 'UTF8')::jsonb;

-- +goose Down
-- reverse: modify "spaces" table
ALTER TABLE "spaces" ALTER COLUMN "policy" TYPE bytea USING convert_to("policy"::text, 'UTF8');
