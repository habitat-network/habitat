-- +goose Up
-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- drop "invite_rows" table
DROP TABLE `invite_rows`;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;

-- +goose Down
-- reverse: drop "invite_rows" table
CREATE TABLE `invite_rows` (
  `id` text NULL,
  `org_id` text NOT NULL,
  `invitee` text NOT NULL,
  `roles` text NOT NULL,
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`id`)
);
CREATE UNIQUE INDEX `idx_invite_org_invitee` ON `invite_rows` (`org_id`, `invitee`);
