package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/pressly/goose/v3"

	"github.com/habitat-network/habitat/internal/atgrp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func init() {
	goose.AddMigrationContext(
		upGrantBridgeDiscoveryMethods,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantBridgeDiscoveryMethods gives every group's admin and member roles
// the bridge discovery method (atgrp.BridgeDiscoveryMethods), which roles
// are now created with, so members of groups made before can list the
// bridged spaces they can read.
//
// It grants that method alone, and only where a role does not allow it yet
// ([atgrp.Store.GrantMethods]), as upGrantBridgeLinkMethods does. Its down
// does nothing.
func upGrantBridgeDiscoveryMethods(ctx context.Context, tx *sql.Tx) error {
	// As in upCopySearchConfig: fgastore's provider has no pear context.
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
	return grantBridgeDiscoveryMethods(ctx, mc)
}

func grantBridgeDiscoveryMethods(ctx context.Context, mc PearMigrationContext) error {
	var owners []string
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Where("type = ? AND skey = ?", habitat_syntax.AtgrpMembersSpaceType, "self").
		Order("owner").Pluck("owner", &owners).Error; err != nil {
		return fmt.Errorf("list groups: %w", err)
	}
	groups := atgrp.NewStore(mc.DB, mc.Spaces)
	for _, owner := range owners {
		group, err := syntax.ParseDID(owner)
		if err != nil {
			return fmt.Errorf("group %q: %w", owner, err)
		}
		exists, err := mc.Spaces.CheckSpaceExists(ctx, atgrp.MembersSpace(group))
		if err != nil {
			return fmt.Errorf("check members space of %s: %w", group, err)
		}
		if !exists {
			continue
		}
		if err := groups.GrantMethods(ctx, group, atgrp.BridgeDiscoveryMethods); err != nil {
			return err
		}
	}
	return nil
}
