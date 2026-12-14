package syntax_test

import (
	"github.com/bluesky-social/indigo/atproto/syntax"
	"testing"

	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestReservedCollectionsIncludesAppAccess(t *testing.T) {
	require.True(t, habitat_syntax.ReservedCollections.Contains(habitat_syntax.AppAccessCollection))
	require.Equal(
		t,
		"network.habitat.space.appAccess",
		string(habitat_syntax.AppAccessCollection),
	)
}

func TestGroupConfigurationSpaceTypes(t *testing.T) {
	require.True(t, habitat_syntax.IsAtgrpConfigurationSpaceType("org.atgrp.meta"))
	require.True(t, habitat_syntax.IsAtgrpConfigurationSpaceType("org.atgrp.members"))
	require.False(t, habitat_syntax.IsAtgrpConfigurationSpaceType("org.atgrp.inbox"))
	require.False(t, habitat_syntax.IsAtgrpConfigurationSpaceType("com.example.modality"))
	require.True(t, habitat_syntax.ReservedCollections.Contains("org.atgrp.space"))
	require.True(t, habitat_syntax.ReservedCollections.Contains("com.atproto.space.policy"))
}

func TestIsBridgeSpaceType(t *testing.T) {
	require.True(t, habitat_syntax.IsBridgeSpaceType("network.habitat.bridge.slack.channel"))
	require.False(t, habitat_syntax.IsBridgeSpaceType("network.habitat.bridge"))
	require.False(t, habitat_syntax.IsBridgeSpaceType("network.habitat.bridgex.a"))
	require.False(t, habitat_syntax.IsBridgeSpaceType("network.habitat.docs"))
}

func TestIsHostReservedSpaceType(t *testing.T) {
	for spaceType, want := range map[syntax.NSID]bool{
		"network.habitat.identity":         true,
		"network.habitat.identityx":        false,
		"network.habitat.bridge.fake.room": false,
		"org.atgrp.members":                false,
	} {
		require.Equal(t, want, habitat_syntax.IsHostReservedSpaceType(spaceType), spaceType)
	}
}

func TestIdentityLinkCollectionReserved(t *testing.T) {
	require.Equal(t, "network.habitat.identity.link", string(habitat_syntax.IdentityLinkCollection))
	require.True(
		t,
		habitat_syntax.ReservedCollections.Contains(habitat_syntax.IdentityLinkCollection),
	)
}
