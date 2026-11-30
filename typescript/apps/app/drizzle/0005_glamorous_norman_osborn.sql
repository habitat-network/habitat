CREATE TABLE `sent_invites` (
	`org_did` text NOT NULL,
	`invitee_did` text NOT NULL,
	`rkey` text NOT NULL,
	`invited_by` text NOT NULL,
	`created_at` integer NOT NULL,
	PRIMARY KEY(`org_did`, `invitee_did`)
);
