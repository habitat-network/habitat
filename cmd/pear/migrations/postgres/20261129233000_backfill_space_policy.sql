-- +goose Up
-- Every space has a policy. Spaces stored without one have been governed by
-- the relationship store, which network.habitat.relationspace.policy names.
UPDATE "spaces" SET "policy" = convert_to('{"$type":"network.habitat.relationspace.policy"}', 'UTF8') WHERE "policy" IS NULL OR length("policy") = 0;

-- +goose Down
-- The backfilled spaces can't be told apart from ones created with this
-- policy, so the backfill is kept.
SELECT 1;
