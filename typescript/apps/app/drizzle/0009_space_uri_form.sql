-- Rewrites space URIs stored in the spaces alpha's at://{did}/space/... form
-- to the stable at:space/{did}/... form. @atproto/syntax 0.8 (#1708) only
-- reads the new form, so a row left in the old one can't be opened: its doc
-- link fails validation, and lookups by the new form miss it.
--
-- Rows the sink has re-indexed under the new form since then already exist
-- beside their old copy. UPDATE OR IGNORE leaves those old copies as they
-- are, and the DELETE that follows drops them, keeping the newer row.

UPDATE OR IGNORE `docs` SET
  `space_uri` = CASE WHEN (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5) THEN 'at:space/' || substr(`space_uri`, 6, instr(`space_uri`, '/space/') - 6) || substr(`space_uri`, instr(`space_uri`, '/space/') + 6) ELSE `space_uri` END,
  `doc_id` = CASE WHEN (`doc_id` GLOB 'at://*/space/*' AND instr(substr(`doc_id`, 6), '/') = instr(`doc_id`, '/space/') - 5) THEN 'at:space/' || substr(`doc_id`, 6, instr(`doc_id`, '/space/') - 6) || substr(`doc_id`, instr(`doc_id`, '/space/') + 6) ELSE `doc_id` END
WHERE (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5)
  OR (`doc_id` GLOB 'at://*/space/*' AND instr(substr(`doc_id`, 6), '/') = instr(`doc_id`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `docs`
WHERE (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5)
  OR (`doc_id` GLOB 'at://*/space/*' AND instr(substr(`doc_id`, 6), '/') = instr(`doc_id`, '/space/') - 5);
--> statement-breakpoint
UPDATE OR IGNORE `doc_access` SET
  `space_uri` = CASE WHEN (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5) THEN 'at:space/' || substr(`space_uri`, 6, instr(`space_uri`, '/space/') - 6) || substr(`space_uri`, instr(`space_uri`, '/space/') + 6) ELSE `space_uri` END,
  `uri` = CASE WHEN (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5) THEN 'at:space/' || substr(`uri`, 6, instr(`uri`, '/space/') - 6) || substr(`uri`, instr(`uri`, '/space/') + 6) ELSE `uri` END
WHERE (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5)
  OR (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `doc_access`
WHERE (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5)
  OR (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5);
--> statement-breakpoint
UPDATE OR IGNORE `doc_org_access` SET
  `space_uri` = CASE WHEN (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5) THEN 'at:space/' || substr(`space_uri`, 6, instr(`space_uri`, '/space/') - 6) || substr(`space_uri`, instr(`space_uri`, '/space/') + 6) ELSE `space_uri` END,
  `uri` = CASE WHEN (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5) THEN 'at:space/' || substr(`uri`, 6, instr(`uri`, '/space/') - 6) || substr(`uri`, instr(`uri`, '/space/') + 6) ELSE `uri` END
WHERE (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5)
  OR (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `doc_org_access`
WHERE (`space_uri` GLOB 'at://*/space/*' AND instr(substr(`space_uri`, 6), '/') = instr(`space_uri`, '/space/') - 5)
  OR (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5);
--> statement-breakpoint
UPDATE OR IGNORE `comments` SET
  `uri` = CASE WHEN (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5) THEN 'at:space/' || substr(`uri`, 6, instr(`uri`, '/space/') - 6) || substr(`uri`, instr(`uri`, '/space/') + 6) ELSE `uri` END,
  `doc_space_uri` = CASE WHEN (`doc_space_uri` GLOB 'at://*/space/*' AND instr(substr(`doc_space_uri`, 6), '/') = instr(`doc_space_uri`, '/space/') - 5) THEN 'at:space/' || substr(`doc_space_uri`, 6, instr(`doc_space_uri`, '/space/') - 6) || substr(`doc_space_uri`, instr(`doc_space_uri`, '/space/') + 6) ELSE `doc_space_uri` END
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`doc_space_uri` GLOB 'at://*/space/*' AND instr(substr(`doc_space_uri`, 6), '/') = instr(`doc_space_uri`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `comments`
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`doc_space_uri` GLOB 'at://*/space/*' AND instr(substr(`doc_space_uri`, 6), '/') = instr(`doc_space_uri`, '/space/') - 5);
--> statement-breakpoint
UPDATE OR IGNORE `comment_replies` SET
  `uri` = CASE WHEN (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5) THEN 'at:space/' || substr(`uri`, 6, instr(`uri`, '/space/') - 6) || substr(`uri`, instr(`uri`, '/space/') + 6) ELSE `uri` END,
  `doc_space_uri` = CASE WHEN (`doc_space_uri` GLOB 'at://*/space/*' AND instr(substr(`doc_space_uri`, 6), '/') = instr(`doc_space_uri`, '/space/') - 5) THEN 'at:space/' || substr(`doc_space_uri`, 6, instr(`doc_space_uri`, '/space/') - 6) || substr(`doc_space_uri`, instr(`doc_space_uri`, '/space/') + 6) ELSE `doc_space_uri` END,
  `comment_uri` = CASE WHEN (`comment_uri` GLOB 'at://*/space/*' AND instr(substr(`comment_uri`, 6), '/') = instr(`comment_uri`, '/space/') - 5) THEN 'at:space/' || substr(`comment_uri`, 6, instr(`comment_uri`, '/space/') - 6) || substr(`comment_uri`, instr(`comment_uri`, '/space/') + 6) ELSE `comment_uri` END
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`doc_space_uri` GLOB 'at://*/space/*' AND instr(substr(`doc_space_uri`, 6), '/') = instr(`doc_space_uri`, '/space/') - 5)
  OR (`comment_uri` GLOB 'at://*/space/*' AND instr(substr(`comment_uri`, 6), '/') = instr(`comment_uri`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `comment_replies`
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`doc_space_uri` GLOB 'at://*/space/*' AND instr(substr(`doc_space_uri`, 6), '/') = instr(`doc_space_uri`, '/space/') - 5)
  OR (`comment_uri` GLOB 'at://*/space/*' AND instr(substr(`comment_uri`, 6), '/') = instr(`comment_uri`, '/space/') - 5);
--> statement-breakpoint
UPDATE OR IGNORE `files` SET
  `uri` = CASE WHEN (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5) THEN 'at:space/' || substr(`uri`, 6, instr(`uri`, '/space/') - 6) || substr(`uri`, instr(`uri`, '/space/') + 6) ELSE `uri` END,
  `space` = CASE WHEN (`space` GLOB 'at://*/space/*' AND instr(substr(`space`, 6), '/') = instr(`space`, '/space/') - 5) THEN 'at:space/' || substr(`space`, 6, instr(`space`, '/space/') - 6) || substr(`space`, instr(`space`, '/space/') + 6) ELSE `space` END
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`space` GLOB 'at://*/space/*' AND instr(substr(`space`, 6), '/') = instr(`space`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `files`
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`space` GLOB 'at://*/space/*' AND instr(substr(`space`, 6), '/') = instr(`space`, '/space/') - 5);
--> statement-breakpoint
UPDATE OR IGNORE `apps` SET
  `uri` = CASE WHEN (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5) THEN 'at:space/' || substr(`uri`, 6, instr(`uri`, '/space/') - 6) || substr(`uri`, instr(`uri`, '/space/') + 6) ELSE `uri` END,
  `space` = CASE WHEN (`space` GLOB 'at://*/space/*' AND instr(substr(`space`, 6), '/') = instr(`space`, '/space/') - 5) THEN 'at:space/' || substr(`space`, 6, instr(`space`, '/space/') - 6) || substr(`space`, instr(`space`, '/space/') + 6) ELSE `space` END
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`space` GLOB 'at://*/space/*' AND instr(substr(`space`, 6), '/') = instr(`space`, '/space/') - 5);
--> statement-breakpoint
DELETE FROM `apps`
WHERE (`uri` GLOB 'at://*/space/*' AND instr(substr(`uri`, 6), '/') = instr(`uri`, '/space/') - 5)
  OR (`space` GLOB 'at://*/space/*' AND instr(substr(`space`, 6), '/') = instr(`space`, '/space/') - 5);
