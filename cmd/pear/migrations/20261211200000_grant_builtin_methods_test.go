package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// Every group whose member role does not yet grant Habitat's methods is given
// them, and a second run changes nothing.
func TestGrantBuiltinMethods(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const member = syntax.DID("did:plc:member")
	const old, other = syntax.DID("did:plc:old"), syntax.DID("did:plc:other")
	for _, group := range []syntax.DID{old, other} {
		_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		require.NoError(t, groups.Bootstrap(ctx, group, member))
		// The member role as groups were first created with it.
		_, _, err = store.PutRecord(
			ctx, atgrp.MembersSpace(group), group, atgrp.RoleCollection, atgrp.MemberRole,
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
				DisplayName: "Member", Default: true,
			}),
		)
		require.NoError(t, err)
	}
	const method = syntax.NSID("network.habitat.relationship.setUserRelation")
	// The creator is also an admin, whose role is stripped of the grant too.
	_, _, err := store.PutRecord(
		ctx, atgrp.MembersSpace(old), old, atgrp.RoleCollection, atgrp.AdminRole,
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{DisplayName: "Admin"}),
	)
	require.NoError(t, err)
	allowed, err := groups.AllowsMethod(ctx, old, member, method)
	require.NoError(t, err)
	require.False(t, allowed)

	for range 2 {
		require.NoError(t, grantBuiltinMethods(ctx, mc))
	}
	for _, group := range []syntax.DID{old, other} {
		allowed, err = groups.AllowsMethod(ctx, group, member, method)
		require.NoError(t, err)
		require.True(t, allowed, group)
	}
}
