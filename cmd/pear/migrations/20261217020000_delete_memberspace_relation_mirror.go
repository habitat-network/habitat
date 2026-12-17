package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func init() {
	goose.AddMigrationContext(
		upDeleteMemberspaceRelationMirror,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upDeleteMemberspaceRelationMirror deletes the userRelation records pear
// wrote into memberspaces to mirror their member lists into OpenFGA. A
// memberspace grants from its member list alone, so they grant nothing and
// its grant rows don't change. Its down does nothing: the mirror isn't
// restored.
func upDeleteMemberspaceRelationMirror(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	return deleteMemberspaceRelationMirror(ctx, mc)
}

func deleteMemberspaceRelationMirror(ctx context.Context, mc PearMigrationContext) error {
	if mc.Spaces == nil {
		return nil
	}
	var rows []struct {
		Owner  string
		Type   string
		Skey   string
		Policy []byte
	}
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Select("owner, type, skey, policy").Find(&rows).Error; err != nil {
		return fmt.Errorf("list spaces: %w", err)
	}
	deleted := 0
	for _, row := range rows {
		policy, err := spaces.ParsePolicy(row.Policy)
		if err != nil || policy.Type != spaces.PolicyMemberSpace {
			continue
		}
		var records []legacyRecordRow
		if err := mc.DB.WithContext(ctx).Table("space_records").
			Select("space_owner", "space_type", "space_skey", "repo", "collection", "rkey").
			Where("space_owner = ? AND space_type = ? AND space_skey = ?",
				row.Owner, row.Type, row.Skey).
			Where("collection = ?", habitat_syntax.UserRelationCollection).
			Find(&records).Error; err != nil {
			return fmt.Errorf("list user relations: %w", err)
		}
		for _, record := range records {
			if err := mc.Spaces.DeleteRecord(ctx, record.space(), syntax.DID(record.Repo),
				syntax.NSID(record.Collection), record.Rkey); err != nil {
				return fmt.Errorf("delete %s/%s in %s: %w",
					record.Collection, record.Rkey, record.space(), err)
			}
			deleted++
		}
	}
	slog.InfoContext(ctx, "deleted memberspace relation mirror", "records", deleted)
	return nil
}
