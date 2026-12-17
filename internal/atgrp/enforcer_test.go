package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestEnforcerAdmitsGroupMembersByRole creates a group and checks the real
// enforcer's decisions against its stored policies and membership records.
func TestEnforcerAdmitsGroupMembersByRole(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models(), hive.Models(), memberspace.Models())
	repo := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	store := NewStore(db, repo)
	ctx := t.Context()

	group, err := NewProvisioner(db, repo, hve).CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)

	registry, err := policies.NewRegistry(policies.Deps{
		Spaces:      repo,
		Members:     memberspace.NewStore(db, nil),
		MemberHooks: spacepolicy.NoHooks{},
		Managing:    managedspace.Disabled{},
		Groups:      store,
	})
	require.NoError(t, err)
	enforcer := policies.NewEnforcer(registry, repo, nil, "did:web:pear.example.com")

	meta := habitat_syntax.ConstructSpaceURI(group, habitat_syntax.AtgrpMetaSpaceType, "self")
	members := MembersSpace(group)
	authorize := func(who syntax.DID, space habitat_syntax.SpaceURI, action spacepolicy.Action) bool {
		t.Helper()
		decision, err := enforcer.Authorize(ctx, spacepolicy.Request{
			Space: space, Actor: spacepolicy.UserActor{DID: who}, Action: action,
		})
		require.NoError(t, err)
		return decision.Allowed
	}

	// The creator holds admin and member, so reads and writes both spaces.
	require.True(t, authorize(creator, meta, spacepolicy.ActionRead))
	require.True(t, authorize(creator, members, spacepolicy.ActionWrite))
	// A stranger can read the public meta space, but nothing else.
	require.True(t, authorize(member, meta, spacepolicy.ActionRead))
	require.False(t, authorize(member, meta, spacepolicy.ActionWrite))
	require.False(t, authorize(member, members, spacepolicy.ActionRead))

	// Admitting them as a member, with their confirmation, opens the members space.
	require.NoError(t, store.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		_, err := store.WithTx(tx).CreateMembership(ctx, group, member, []string{MemberRole})
		return err
	}))
	value, err := spaces.MarshalRecord(atgrp_api.OrgAtgrpConfirmation{
		CreatedAt: "2026-11-30T00:00:00Z",
	})
	require.NoError(t, err)
	_, _, err = repo.PutRecord(ctx, members, member, ConfirmationCollection, "self", value)
	require.NoError(t, err)
	require.True(t, authorize(member, members, spacepolicy.ActionRead))
	require.True(t, authorize(member, members, spacepolicy.ActionWrite))
	require.False(t, authorize(member, meta, spacepolicy.ActionWrite))
}
