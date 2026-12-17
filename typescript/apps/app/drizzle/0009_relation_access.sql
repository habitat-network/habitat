-- Relations list the access they grant (network.habitat.relationship's
-- space scopes) instead of naming a role. Each stored role becomes the access
-- list it granted, as JSON; a row naming no known role is dropped (the
-- index is rebuilt from the relation records).
DELETE FROM `doc_access` WHERE `relation` IS NULL OR `relation` NOT IN ('reader', 'writer', 'manager', 'owner');--> statement-breakpoint
ALTER TABLE `doc_access` RENAME COLUMN `relation` TO `access`;--> statement-breakpoint
UPDATE `doc_access` SET `access` = CASE `access`
  WHEN 'reader' THEN '["read"]'
  WHEN 'writer' THEN '["read","create","update","delete"]'
  WHEN 'manager' THEN '["read","create","update","delete","manage:update"]'
  WHEN 'owner' THEN '["read","create","update","delete","manage:update","manage:delete"]'
  END;--> statement-breakpoint
DELETE FROM `doc_org_access` WHERE `relation` IS NULL OR `relation` NOT IN ('reader', 'writer', 'manager', 'owner');--> statement-breakpoint
ALTER TABLE `doc_org_access` RENAME COLUMN `relation` TO `access`;--> statement-breakpoint
UPDATE `doc_org_access` SET `access` = CASE `access`
  WHEN 'reader' THEN '["read"]'
  WHEN 'writer' THEN '["read","create","update","delete"]'
  WHEN 'manager' THEN '["read","create","update","delete","manage:update"]'
  WHEN 'owner' THEN '["read","create","update","delete","manage:update","manage:delete"]'
  END;
