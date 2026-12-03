package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A group whose member role predates its space permissions gets them, so its
// members can create the group's files; a second run changes nothing.
func TestGrantMemberSpacePermissions(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	// Without stores (as here) the migration has nothing to do.
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	groups := atgrp.NewStore(d, store)
	mc := PearMigrationContext{DB: d, Spaces: store}

	group := syntax.DID("did:plc:oldgroup")
	member := syntax.DID("did:plc:member")
	_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	require.NoError(t, groups.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		g := groups.WithTx(tx)
		if err := g.Bootstrap(ctx, group, "did:plc:creator"); err != nil {
			return err
		}
		_, err := g.CreateMembership(ctx, group, member, []string{atgrp.MemberRole})
		return err
	}))
	// The member role as groups were bootstrapped before this migration.
	_, _, err = store.PutRecord(ctx, atgrp.MembersSpace(group), group,
		atgrp.RoleCollection, atgrp.MemberRole,
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
			DisplayName: "Member", Default: true,
		}))
	require.NoError(t, err)

	files := habitat_syntax.ConstructSpaceURI(group, "network.habitat.drop", "")
	canCreate := func() bool {
		t.Helper()
		access, err := groups.LoadAccess(ctx, group, member)
		require.NoError(t, err)
		return access.Permissions.AllowsManage(files, "create")
	}
	require.False(t, canCreate())
	for range 2 {
		require.NoError(t, grantMemberSpacePermissions(ctx, mc))
	}
	require.True(t, canCreate())
}
