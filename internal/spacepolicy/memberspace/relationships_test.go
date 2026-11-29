package memberspace_test

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

type fakeRoles map[syntax.DID][]habitat_syntax.SpaceRole

func (f fakeRoles) CheckUserHasSpaceRole(
	_ context.Context,
	did syntax.DID,
	_ habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (bool, error) {
	for _, r := range f[did] {
		if r == role {
			return true, nil
		}
	}
	return false, nil
}

func TestRelationshipMembers(t *testing.T) {
	members := memberspace.NewRelationshipMembers(fakeRoles{
		writer: {habitat_syntax.SpaceRoleReader, habitat_syntax.SpaceRoleWriter},
		reader: {habitat_syntax.SpaceRoleReader},
	})
	tests := []struct {
		did    syntax.DID
		want   memberspace.Member
		listed bool
	}{
		{writer, memberspace.Member{Read: true, Write: true}, true},
		{reader, memberspace.Member{Read: true}, true},
		{other, memberspace.Member{}, false},
	}
	for _, tt := range tests {
		got, listed, err := members.GetMember(t.Context(), space, tt.did)
		require.NoError(t, err)
		require.Equal(t, tt.listed, listed, tt.did)
		require.Equal(t, tt.want, got, tt.did)
	}
}
