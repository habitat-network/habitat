package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The legacy community.opensocial space types, and the prefix of its record
// collections.
var legacySpaceTypes = []string{"community.opensocial.members", "community.opensocial.about"}

const legacyCollectionPattern = "community.opensocial.%"

func init() {
	goose.AddMigrationContext(
		upDeleteLegacyGroups,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upDeleteLegacyGroups removes what is left of legacy community.opensocial
// groups now that every one has its org.atgrp equivalent: spaceRelations that
// share a space with a legacy members space's holders, community.opensocial
// records in other spaces (such as access records), and the legacy members and
// about spaces with their records and grants. Running it again finds nothing
// to remove. Its down does nothing: the legacy data isn't restored.
func upDeleteLegacyGroups(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	if mc.Spaces == nil || mc.Relations == nil {
		return nil
	}
	return deleteLegacyGroups(ctx, mc)
}

type legacyRecordRow struct {
	SpaceOwner string
	SpaceType  string
	SpaceSkey  string
	Repo       string
	Collection string
	Rkey       string
	ValueJSON  []byte `gorm:"column:value_json"`
}

func (r legacyRecordRow) space() habitat_syntax.SpaceURI {
	return habitat_syntax.ConstructSpaceURI(
		syntax.DID(r.SpaceOwner), syntax.NSID(r.SpaceType), habitat_syntax.SpaceKey(r.SpaceSkey),
	)
}

func deleteLegacyGroups(ctx context.Context, mc PearMigrationContext) error {
	relations := mc.Relations(mc.DB)
	revoked, err := revokeLegacyRelations(ctx, mc, relations)
	if err != nil {
		return err
	}

	var records []legacyRecordRow
	if err := mc.DB.WithContext(ctx).Table("space_records").
		Select("space_owner", "space_type", "space_skey", "repo", "collection", "rkey").
		Where("collection LIKE ? AND space_type NOT IN ?", legacyCollectionPattern, legacySpaceTypes).
		Where("deleted_at IS NULL").
		Find(&records).Error; err != nil {
		return fmt.Errorf("list legacy records: %w", err)
	}
	for _, record := range records {
		if err := mc.Spaces.DeleteRecord(
			ctx,
			record.space(),
			syntax.DID(record.Repo),
			syntax.NSID(record.Collection),
			record.Rkey,
		); err != nil {
			return fmt.Errorf("delete %s/%s in %s: %w",
				record.Collection, record.Rkey, record.space(), err)
		}
	}

	var spaces []legacyRecordRow
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Select("owner AS space_owner", "type AS space_type", "skey AS space_skey").
		Where("type IN ?", legacySpaceTypes).
		Find(&spaces).Error; err != nil {
		return fmt.Errorf("list legacy spaces: %w", err)
	}
	for _, row := range spaces {
		space := row.space()
		if err := relations.UnsafeRevokeAllSpaceRoles(ctx, space); err != nil {
			return fmt.Errorf("revoke grants on %s: %w", space, err)
		}
		if err := mc.Spaces.DeleteSpace(ctx, space); err != nil {
			return fmt.Errorf("delete %s: %w", space, err)
		}
	}
	slog.InfoContext(ctx, "deleted legacy community.opensocial groups",
		"spaces", len(spaces), "records", len(records), "relations", revoked)
	return nil
}

// revokeLegacyRelations removes every spaceRelation whose subject is a legacy
// members space, and returns how many it removed.
func revokeLegacyRelations(
	ctx context.Context, mc PearMigrationContext, relations Relations,
) (int, error) {
	var rows []legacyRecordRow
	if err := mc.DB.WithContext(ctx).Table("space_records").
		Select("space_owner", "space_type", "space_skey", "repo", "value_json").
		Where("collection = ?", habitat_syntax.SpaceRelationCollection).
		Where("deleted_at IS NULL").
		Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("list space relations: %w", err)
	}
	revoked := 0
	for _, row := range rows {
		if row.Repo != row.SpaceOwner {
			continue
		}
		var relation struct {
			Subject     string `json:"subject"`
			SubjectRole string `json:"subjectRole"`
		}
		if err := json.Unmarshal(row.ValueJSON, &relation); err != nil {
			continue
		}
		subject, err := habitat_syntax.ParseSpaceURI(relation.Subject)
		if err != nil || subject.SpaceType() != syntax.NSID(legacySpaceTypes[0]) {
			continue
		}
		if err := relations.RevokeSpaceRole(
			ctx, subject, habitat_syntax.SpaceRole(relation.SubjectRole), row.space(),
		); err != nil {
			return 0, fmt.Errorf("revoke %s's relation on %s: %w", subject, row.space(), err)
		}
		revoked++
	}
	return revoked, nil
}
