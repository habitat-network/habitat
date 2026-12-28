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
		upGrantBuiltinMethods,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upGrantBuiltinMethods gives every group's admin and member roles the rpc:
// permissions those roles are now created with. Pear decides who may call a
// group's methods, and what it signs for as a group, by those permissions
// alone, so a group made before a method was granted by role would lose it:
// members could no longer use the group's MCP servers, LLM connections and
// search, and the group's sessions could no longer share its docs.
//
// A role that already holds a permission, or that the group has deleted, is
// left alone, so this is safe to run again. Its down does nothing: the
// permissions are also what new groups get.
func upGrantBuiltinMethods(ctx context.Context, tx *sql.Tx) error {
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
	return grantBuiltinMethods(ctx, mc)
}

func grantBuiltinMethods(ctx context.Context, mc PearMigrationContext) error {
	groups := atgrp.NewStore(mc.DB, mc.Spaces)
	return eachGroup(ctx, mc, func(group syntax.DID) error {
		return groups.GrantBuiltinMethods(ctx, group)
	})
}

// eachGroup calls f with every group that has a members space.
func eachGroup(
	ctx context.Context, mc PearMigrationContext, f func(group syntax.DID) error,
) error {
	var owners []string
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Where("type = ? AND skey = ?", habitat_syntax.AtgrpMembersSpaceType, "self").
		Order("owner").Pluck("owner", &owners).Error; err != nil {
		return fmt.Errorf("list groups: %w", err)
	}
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
		if err := f(group); err != nil {
			return err
		}
	}
	return nil
}
