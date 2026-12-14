package atgrp

import (
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func newProvisioner(t *testing.T) (*Provisioner, *Store, *spaces.Store) {
	t.Helper()
	db := db_testutil.NewDB(t, spaces.Models(), hive.Models())
	repo := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	return NewProvisioner(db, repo, hve), NewStore(db, repo), repo
}

func TestCreateGroup(t *testing.T) {
	p, store, repo := newProvisioner(t)
	ctx := t.Context()

	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)

	t.Run("spaces carry group policies", func(t *testing.T) {
		meta, err := repo.GetSpacePolicy(ctx, habitat_syntax.ConstructSpaceURI(
			group, habitat_syntax.AtgrpMetaSpaceType, "self"))
		require.NoError(t, err)
		require.Equal(t, spaces.PolicyAtgrp, meta.Type)
		require.True(t, meta.PublicRead)
		members, err := repo.GetSpacePolicy(ctx, MembersSpace(group))
		require.NoError(t, err)
		require.Equal(t, spaces.PolicyAtgrp, members.Type)
		require.False(t, members.PublicRead)
	})

	t.Run("meta has about and config", func(t *testing.T) {
		meta := habitat_syntax.ConstructSpaceURI(group, habitat_syntax.AtgrpMetaSpaceType, "self")
		about, err := repo.GetRecord(ctx, meta, group, AboutCollection, "self")
		require.NoError(t, err)
		require.Equal(t, "Gardeners", about.Value["displayName"])
		config, err := repo.GetRecord(ctx, meta, group, ConfigCollection, "self")
		require.NoError(t, err)
		require.Equal(t, "invite", config.Value["joinPolicy"])
	})

	t.Run("creator is admin and member", func(t *testing.T) {
		membership, err := store.GetMembership(ctx, group, creator)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{AdminRole, MemberRole}, membership.Roles)
		defaults, err := store.DefaultRoles(ctx, group)
		require.NoError(t, err)
		require.Equal(t, []string{MemberRole}, defaults)
	})
}

func TestCreateGroupRejectsBadInput(t *testing.T) {
	p, _, _ := newProvisioner(t)
	about := atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"}
	tests := []struct {
		name string
		in   CreateGroupInput
		want error
	}{
		{
			"dotted handle",
			CreateGroupInput{Handle: "a.b", Creator: creator, About: about},
			identity.ErrInvalidHandle,
		},
		{
			"uppercase handle",
			CreateGroupInput{Handle: "Gardeners", Creator: creator, About: about},
			identity.ErrInvalidHandle,
		},
		{"missing name", CreateGroupInput{Handle: "gardeners", Creator: creator}, ErrInvalidRecord},
		{"bad join policy", CreateGroupInput{
			Handle: "gardeners", Creator: creator, About: about, JoinPolicy: "whenever",
		}, ErrInvalidJoinPolicy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := p.CreateGroup(t.Context(), tt.in)
			require.ErrorIs(t, err, tt.want)
		})
	}
	_, err := p.CreateGroup(t.Context(), CreateGroupInput{
		Handle: "gardeners", Creator: syntax.DID("nope"), About: about,
	})
	require.Error(t, err)
}

func TestProvisionerGroupHandleAvailable(t *testing.T) {
	p, _, _ := newProvisioner(t)
	ctx := t.Context()

	available, err := p.GroupHandleAvailable(ctx, "gardeners")
	require.NoError(t, err)
	require.True(t, available)

	_, err = p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	available, err = p.GroupHandleAvailable(ctx, "gardeners")
	require.NoError(t, err)
	require.False(t, available)

	// A hyphen joins a member's name to its group's ("alice-gardeners"), and
	// that joined label has to leave room for the member's name.
	for _, handle := range []string{"a.b", "my-group", "Gardeners", strings.Repeat("g", 33)} {
		_, err = p.GroupHandleAvailable(ctx, handle)
		require.ErrorIs(t, err, identity.ErrInvalidHandle, handle)
	}
}
