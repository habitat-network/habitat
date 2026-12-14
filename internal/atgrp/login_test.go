package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestStoreAnswersGroupSignIn(t *testing.T) {
	p, store, repo := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners", Description: "We garden"},
	})
	require.NoError(t, err)

	isGroup, err := store.IsGroup(ctx, group)
	require.NoError(t, err)
	require.True(t, isGroup)
	isGroup, err = store.IsGroup(ctx, creator)
	require.NoError(t, err)
	require.False(t, isGroup, "a person is not a group")

	member, err := store.IsMember(ctx, group, creator)
	require.NoError(t, err)
	require.True(t, member)
	member, err = store.IsMember(ctx, group, syntax.DID("did:plc:stranger"))
	require.NoError(t, err)
	require.False(t, member)

	about, err := store.About(ctx, group)
	require.NoError(t, err)
	require.Equal(t, "Gardeners", about.DisplayName)
	require.Equal(t, "We garden", about.Description)

	_, err = store.About(ctx, creator)
	require.Error(t, err, "a person has no group profile")

	// An app approved to act as the group is noted in its members space, and
	// a later approval replaces the earlier note.
	const clientID = "https://app.example.com/client-metadata.json"
	require.NoError(t, store.RecordAppAccess(ctx, group, clientID, []string{"atproto"}))
	require.NoError(t, store.RecordAppAccess(
		ctx, group, clientID, []string{"atproto", "space:*"},
	))
	rkey, err := habitat_syntax.AppAccessRkey(clientID)
	require.NoError(t, err)
	record, err := repo.GetRecord(
		ctx, MembersSpace(group), group, habitat_syntax.AppAccessCollection, rkey,
	)
	require.NoError(t, err)
	require.Equal(t, []any{"atproto", "space:*"}, record.Value["scopes"])
	require.Error(t, store.RecordAppAccess(ctx, group, "", nil), "an empty client ID")
}

func TestStoreMembershipsAmongMatchesIsMember(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle: "gardeners", Creator: creator,
		About: atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	joined, left := syntax.DID("did:plc:joined"), syntax.DID("did:plc:left")
	require.NoError(t, store.Admit(ctx, group, joined))
	require.NoError(t, store.Admit(ctx, group, left))
	require.NoError(t, store.Leave(ctx, group, left))

	dids := []syntax.DID{creator, joined, left, "did:plc:stranger", group, joined}
	members, err := store.MembershipsAmong(ctx, group, dids)
	require.NoError(t, err)
	for _, did := range dids {
		want, err := store.IsMember(ctx, group, did)
		require.NoError(t, err)
		_, got := members[did]
		require.Equal(t, want, got, "%s", did)
	}
	require.Len(t, members, 3, "only members are in the set")
	membership, err := store.GetMembership(ctx, group, joined)
	require.NoError(t, err)
	require.Equal(t, membership.CreatedAt, members[joined], "a member's stamp is its createdAt")

	none, err := store.MembershipsAmong(ctx, group, nil)
	require.NoError(t, err)
	require.Empty(t, none)
}

// A membership's stamp survives role changes and differs after leaving and
// rejoining, however quickly: the bridge ties its grants to it.
func TestStoreMembershipStampChangesOnlyOnRejoin(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle: "gardeners", Creator: creator,
		About: atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	member := syntax.DID("did:plc:member")
	stamp := func() string {
		t.Helper()
		got, err := store.MembershipsAmong(ctx, group, []syntax.DID{member})
		require.NoError(t, err)
		return got[member]
	}
	require.NoError(t, store.Admit(ctx, group, member))
	first := stamp()
	require.NotEmpty(t, first)

	membership, err := store.GetMembership(ctx, group, member)
	require.NoError(t, err)
	require.NoError(t, store.putMembershipRoles(ctx, group, member, membership.CreatedAt,
		append(membership.Roles, AdminRole)))
	require.Equal(t, first, stamp(), "a role change keeps the membership")

	seen := map[string]bool{first: true}
	for range 5 {
		require.NoError(t, store.Leave(ctx, group, member))
		require.NoError(t, store.Admit(ctx, group, member))
		next := stamp()
		require.False(t, seen[next], "rejoining is a new membership")
		seen[next] = true
	}
}
