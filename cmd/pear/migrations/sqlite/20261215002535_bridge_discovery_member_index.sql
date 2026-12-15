-- +goose Up
-- drop index "idx_bridge_grants_member" from table: "bridge_grants"
DROP INDEX `idx_bridge_grants_member`;

-- +goose Down
-- reverse: drop index "idx_bridge_grants_member" from table: "bridge_grants"
CREATE INDEX `idx_bridge_grants_member` ON `bridge_grants` (`member`);
