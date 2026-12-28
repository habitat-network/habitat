package atgrp

import (
	"strings"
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
	approved, err := store.HasAppAccess(ctx, group, clientID)
	require.NoError(t, err)
	require.False(t, approved)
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
	require.Equal(t, clientID, record.Value["clientId"])
	require.Equal(t, []any{"atproto", "space:*"}, record.Value["scopes"])
	require.Error(t, store.RecordAppAccess(ctx, group, "", nil), "an empty client ID")
	approved, err = store.HasAppAccess(ctx, group, clientID)
	require.NoError(t, err)
	require.True(t, approved)
	approved, err = store.HasAppAccess(ctx, group, "https://other.example/client.json")
	require.NoError(t, err)
	require.False(t, approved)

	// A loopback client ID carries its scopes, so it can be longer than a
	// record key; the approval is still recorded.
	longClientID := "http://localhost?scope=" + strings.Repeat("a", 1000)
	require.NoError(t, store.RecordAppAccess(ctx, group, longClientID, []string{"atproto"}))
	rkey, err = habitat_syntax.AppAccessRkey(longClientID)
	require.NoError(t, err)
	_, err = repo.GetRecord(
		ctx, MembersSpace(group), group, habitat_syntax.AppAccessCollection, rkey,
	)
	require.NoError(t, err)
}

func TestHasAppAccess(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	const clientID = "https://app.example.com/client-metadata.json"

	has, err := store.HasAppAccess(ctx, group, clientID)
	require.NoError(t, err)
	require.False(t, has, "no app has been approved yet")

	require.NoError(t, store.RecordAppAccess(ctx, group, clientID, []string{"atproto"}))
	has, err = store.HasAppAccess(ctx, group, clientID)
	require.NoError(t, err)
	require.True(t, has)

	has, err = store.HasAppAccess(ctx, group, "https://other.example.com/client-metadata.json")
	require.NoError(t, err)
	require.False(t, has, "another client")
}
