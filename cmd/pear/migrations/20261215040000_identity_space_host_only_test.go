package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// An identity space stored with the old admin read grant loses it; one that
// is already host-only is left as it is.
func TestIdentitySpaceHostOnly(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const granted, clean = syntax.DID("did:plc:granted"), syntax.DID("did:plc:clean")
	for _, group := range []syntax.DID{granted, clean} {
		_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		require.NoError(t, groups.Bootstrap(ctx, group, "did:plc:admin"))
		_, err = groups.EnsureIdentitySpace(ctx, group)
		require.NoError(t, err)
	}
	old := spaces.Policy{
		Type: spaces.PolicyAtgrp, Unlisted: true,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true}},
	}
	require.NoError(t, groups.WithGroupTx(ctx, granted, func(tx *gorm.DB) error {
		return spaces.SetGroupSpacePolicy(ctx, store.WithTx(tx), atgrp.IdentitySpace(granted), old)
	}))
	rev := func(group syntax.DID) string {
		t.Helper()
		r, err := store.SpaceRev(ctx, atgrp.IdentitySpace(group))
		require.NoError(t, err)
		return r.String()
	}
	cleanRev := rev(clean)

	for range 2 {
		require.NoError(t, identitySpacesHostOnly(ctx, mc))
		for _, group := range []syntax.DID{granted, clean} {
			policy, err := store.GetSpacePolicy(ctx, atgrp.IdentitySpace(group))
			require.NoError(t, err)
			require.Equal(t, spaces.PolicyAtgrp, policy.Type, group)
			require.Empty(t, policy.Grants, group)
			require.True(t, policy.Unlisted, group)
		}
	}
	require.Equal(t, cleanRev, rev(clean), "a host-only space is not rewritten")
}
