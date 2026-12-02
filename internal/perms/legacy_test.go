package perms

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// fakeLegacy grants readable spaces through access records, and holds the
// legacy members spaces each DID belongs to.
type fakeLegacy struct {
	readable map[syntax.DID]habitat_syntax.SpaceURI
	members  map[syntax.DID][]habitat_syntax.SpaceURI
}

func (f fakeLegacy) CheckPermission(
	_ context.Context, did syntax.DID, space habitat_syntax.SpaceURI,
) (bool, error) {
	return f.readable[did] == space, nil
}

func (f fakeLegacy) ListMemberSpaces(
	_ context.Context, did syntax.DID,
) ([]habitat_syntax.SpaceURI, error) {
	return f.members[did], nil
}

// Legacy community.opensocial access records and members spaces still grant
// reads while pear's admin frontend uses them.
func TestStoreCheckUserHasSpaceRoleAcceptsLegacyGrants(t *testing.T) {
	ctx := t.Context()
	org := syntax.DID("did:plc:org")
	legacyMembers := habitat_syntax.ConstructSpaceURI(org, "community.opensocial.members", "self")
	base := newTestStore(t)
	shared := newSpace(t, base.spaces, docsType, "doc1")
	_, err := base.SetSpaceRoleRelation(
		ctx, legacyMembers, habitat_syntax.SpaceRoleReader, shared, habitat_syntax.SpaceRoleReader,
	)
	require.NoError(t, err)
	s := base.WithLegacy(fakeLegacy{
		readable: map[syntax.DID]habitat_syntax.SpaceURI{alice: legacyMembers},
		members:  map[syntax.DID][]habitat_syntax.SpaceURI{alice: {legacyMembers}},
	})

	ok, err := s.CheckUserHasSpaceRole(ctx, alice, legacyMembers, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.True(t, ok, "the access record grants the members space")
	ok, err = s.CheckUserHasSpaceRole(ctx, alice, shared, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.True(t, ok, "a space shared with the legacy org's members")
	ok, err = s.CheckUserHasSpaceRole(ctx, bob, shared, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.False(t, ok, "a non-member reads neither")

	ok, err = base.CheckUserHasSpaceRole(ctx, alice, legacyMembers, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.False(t, ok, "without legacy access nothing is granted")
}
