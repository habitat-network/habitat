CREATE TABLE `memories` (
	`uri` text PRIMARY KEY NOT NULL,
	`space_uri` text NOT NULL,
	`org_did` text NOT NULL,
	`author_did` text NOT NULL,
	`title` text,
	`content` text NOT NULL,
	`client` text,
	`created_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX `memories_org_created` ON `memories` (`org_did`,`created_at`);--> statement-breakpoint
CREATE TABLE `memory_access` (
	`subject_did` text NOT NULL,
	`space_uri` text NOT NULL,
	`uri` text NOT NULL,
	`relation` text NOT NULL,
	`updated_at` integer NOT NULL,
	PRIMARY KEY(`subject_did`, `space_uri`)
);
--> statement-breakpoint
CREATE INDEX `memory_access_uri` ON `memory_access` (`uri`);