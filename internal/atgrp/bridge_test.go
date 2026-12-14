package atgrp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const bridgedType = "network.habitat.bridge.fake.room"

// bridgedSpace creates a bridged space in testGroup through the lower-level
// store, as the bridge kit will, and has the group write a record to it so
// group-wide walks would list it.
func bridgedSpace(
	t *testing.T, repo *spaces.Store, policy spaces.Policy,
) habitat_syntax.SpaceURI {
	t.Helper()
	ctx := t.Context()
	uri, err := repo.CreateSpace(ctx, testGroup, bridgedType, "room", spaces.Policy{
		Type: spaces.PolicyRelationSpace,
	})
	require.NoError(t, err)
	require.NoError(t, spaces.SetGroupSpacePolicy(ctx, repo, uri, policy))
	_, _, err = repo.PutRecord(
		ctx, uri, testGroup, "org.example.post", "one",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"n": 1}),
	)
	require.NoError(t, err)
	return uri
}

func TestAuthorizeGroupScopesSkipsBridgedSpaces(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	group := testGroup
	// Were the space not skipped, this grant would add a scope naming it for
	// the admin's role.
	uri := bridgedSpace(t, repo, spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: AdminRole, Read: true,
			Permissions: []string{"space:*?collection=org.example.post&action=update"},
		}},
	})
	listed, err := repo.ListSpaces(ctx, testGroup, &group, nil)
	require.NoError(t, err)
	require.Contains(t, listed, uri, "the group's walk would see the bridged space")

	requested := []string{"atproto", "space:*?collection=*&action=read&action=create&action=update"}
	scopes, err := s.AuthorizeGroupScopes(ctx, testGroup, creator, requested)
	require.NoError(t, err)
	for _, got := range scopes {
		require.NotContains(t, got, bridgedType)
	}
	require.Contains(t, scopes, "atproto")
	require.Contains(t, scopes, "space:*?action=read")
	require.Contains(t, scopes, "space:*?action=create&collection=%2A")
}

func TestGroupSpaceWritesRejectBridgeType(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	policy := spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: AdminRole, Read: true, Write: true}},
	}
	token := scope.Granted([]string{
		"space:*?authority=*&collection=*&action=create&action=update&action=delete" +
			"&manage=create&manage=update&manage=delete",
	}, testGroup)

	t.Run("create", func(t *testing.T) {
		_, err := s.CreateSpaceAs(ctx, testGroup, creator, token, bridgedType, "made", policy)
		require.ErrorIs(t, err, spaces.ErrReservedSpace)
		exists, err := repo.CheckSpaceExists(
			ctx, habitat_syntax.ConstructSpaceURI(testGroup, bridgedType, "made").AtSpace(),
		)
		require.NoError(t, err)
		require.False(t, exists)
	})

	uri := bridgedSpace(t, repo, policy)
	t.Run("update policy", func(t *testing.T) {
		err := s.UpdateSpacePolicyAs(ctx, uri, creator, token, spaces.Policy{
			Type: spaces.PolicyAtgrp, PublicRead: true,
		})
		require.ErrorIs(t, err, spaces.ErrReservedSpace)
	})
	t.Run("delete", func(t *testing.T) {
		require.ErrorIs(t, s.DeleteSpaceAs(ctx, uri, creator, token), spaces.ErrReservedSpace)
		exists, err := repo.CheckSpaceExists(ctx, uri.AtSpace())
		require.NoError(t, err)
		require.True(t, exists)
	})
}
