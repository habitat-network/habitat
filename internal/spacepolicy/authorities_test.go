package spacepolicy_test

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ownerRoles grants the owner role to each listed DID on every space.
type ownerRoles map[syntax.DID]bool

func (o ownerRoles) CheckUserHasSpaceRole(
	_ context.Context,
	did syntax.DID,
	_ habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (bool, error) {
	return role == habitat_syntax.SpaceRoleOwner && o[did], nil
}

func TestHostedAuthorities(t *testing.T) {
	const host = syntax.DID("did:web:pear.example.com")
	creator := syntax.DID("did:plc:creator")
	hosted := habitat_syntax.ConstructSpaceURI(host, "com.example.space", "a")
	owned := habitat_syntax.ConstructSpaceURI(authority, "com.example.space", "a")
	auth := spacepolicy.NewHostedAuthorities(host, ownerRoles{creator: true})
	tests := []struct {
		name  string
		space habitat_syntax.SpaceURI
		did   syntax.DID
		want  bool
	}{
		{"the owner DID", owned, authority, true},
		{"an owner relationship on someone else's space", owned, creator, false},
		{"the creator of a host-owned space", hosted, creator, true},
		{"anyone else on a host-owned space", hosted, alice, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := auth.IsAuthority(t.Context(), tt.space, tt.did)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestSpaceOwnerAuthority(t *testing.T) {
	ok, err := spacepolicy.SpaceOwnerAuthority{}.IsAuthority(t.Context(), space, authority)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = spacepolicy.SpaceOwnerAuthority{}.IsAuthority(t.Context(), space, alice)
	require.NoError(t, err)
	require.False(t, ok)
}
