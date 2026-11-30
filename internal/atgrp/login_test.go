package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
)

func TestStoreAnswersGroupSignIn(t *testing.T) {
	p, store, _ := newProvisioner(t)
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
}
