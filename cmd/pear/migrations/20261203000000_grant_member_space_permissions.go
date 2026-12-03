package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/atgrp"
)

func init() {
	goose.AddMigrationContext(
		upGrantMemberSpacePermissions,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantMemberSpacePermissions gives every existing group's member role full
// permissions over the group's spaces, which new groups' member roles hold
// from the start, so a member's own group session can create and write the
// group's docs and files. Roles that already hold it are left alone, so this
// is safe to run again. Its down does nothing: taking the grant back would
// also take back what admins have granted since.
func upGrantMemberSpacePermissions(ctx context.Context, tx *sql.Tx) error {
	// As in upMigrateLegacyGroups: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	if mc.Spaces == nil {
		return nil
	}
	return grantMemberSpacePermissions(ctx, mc)
}

func grantMemberSpacePermissions(ctx context.Context, mc PearMigrationContext) error {
	var owners []string
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Where("type = ? AND skey = ?", atgrp.MembersSpaceType, "self").
		Order("owner").Pluck("owner", &owners).Error; err != nil {
		return fmt.Errorf("list groups: %w", err)
	}
	groups := atgrp.NewStore(mc.DB, mc.Spaces)
	for _, owner := range owners {
		group, err := syntax.ParseDID(owner)
		if err != nil {
			return fmt.Errorf("group %q: %w", owner, err)
		}
		if err := groups.GrantMemberSpacePermissions(ctx, group); err != nil {
			return fmt.Errorf("group %s: %w", group, err)
		}
	}
	return nil
}
