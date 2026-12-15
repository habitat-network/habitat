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
		upIdentitySpaceHostOnly,
		func(context.Context, *sql.Tx) error { return nil },
	)
}

// upIdentitySpaceHostOnly gives every group's identity space the host-only
// policy: identity spaces were first created granting read to the admin
// role. The enforcer already admits only the space's authority there
// (spacepolicy.DenyHostOnly); this takes the stale grant out of the stored
// and published policy too. atgrp.Store.EnsureIdentitySpace rewrites a space
// whose policy is not the host-only one, so it is called for each. Its down
// does nothing.
func upIdentitySpaceHostOnly(ctx context.Context, tx *sql.Tx) error {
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
	return identitySpacesHostOnly(ctx, mc)
}

func identitySpacesHostOnly(ctx context.Context, mc PearMigrationContext) error {
	var owners []string
	if err := mc.DB.WithContext(ctx).Table("spaces").
		Where("type = ? AND skey = ?", habitat_syntax.IdentitySpaceType, "self").
		Order("owner").Pluck("owner", &owners).Error; err != nil {
		return fmt.Errorf("list identity spaces: %w", err)
	}
	groups := atgrp.NewStore(mc.DB, mc.Spaces)
	for _, owner := range owners {
		group, err := syntax.ParseDID(owner)
		if err != nil {
			return fmt.Errorf("group %q: %w", owner, err)
		}
		// EnsureIdentitySpace runs in the group's transaction, which needs
		// its members space.
		exists, err := mc.Spaces.CheckSpaceExists(ctx, atgrp.MembersSpace(group))
		if err != nil {
			return fmt.Errorf("check members space of %s: %w", group, err)
		}
		if !exists {
			continue
		}
		if _, err := groups.EnsureIdentitySpace(ctx, group); err != nil {
			return fmt.Errorf("identity space of %s: %w", group, err)
		}
	}
	return nil
}
