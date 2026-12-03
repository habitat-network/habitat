CREATE TABLE `group_connections` (
	`org_did` text NOT NULL,
	`member_did` text NOT NULL,
	`name` text NOT NULL,
	`connected_at` integer NOT NULL,
	PRIMARY KEY(`org_did`, `member_did`)
);
--> statement-breakpoint
CREATE INDEX `group_connections_member` ON `group_connections` (`member_did`);--> statement-breakpoint
-- Group sessions are each member's own now, kept under member:<member>|<org>.
-- The sessions members approved to manage a group become their connections.
UPDATE `oauth_sessions` SET `did` = 'member:' || substr(`did`, 8) WHERE `did` LIKE 'manage:%';
--> statement-breakpoint
-- A group's shared session was approved by the member who connected it, and
-- pear narrowed it to their roles, so it becomes theirs (unless they already
-- hold one of their own).
UPDATE `oauth_sessions` SET `did` = 'member:' || (
	SELECT `connected_by` FROM `connected_orgs` WHERE `org_did` = `oauth_sessions`.`did`
) || '|' || `did`
WHERE `did` IN (SELECT `org_did` FROM `connected_orgs`)
	AND NOT EXISTS (
		SELECT 1 FROM `oauth_sessions` AS `own`
		JOIN `connected_orgs` AS `c` ON `c`.`org_did` = `oauth_sessions`.`did`
		WHERE `own`.`did` = 'member:' || `c`.`connected_by` || '|' || `c`.`org_did`
	);
--> statement-breakpoint
DELETE FROM `oauth_sessions` WHERE `did` IN (SELECT `org_did` FROM `connected_orgs`);
--> statement-breakpoint
INSERT INTO `group_connections` (`org_did`, `member_did`, `name`, `connected_at`)
SELECT
	substr(`did`, instr(`did`, '|') + 1),
	substr(`did`, 8, instr(`did`, '|') - 8),
	coalesce(
		(SELECT `name` FROM `connected_orgs` WHERE `org_did` = substr(`oauth_sessions`.`did`, instr(`oauth_sessions`.`did`, '|') + 1)),
		''
	),
	`updated_at`
FROM `oauth_sessions`
WHERE `did` LIKE 'member:%|%';
