package perms

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// fakeGroups holds the members spaces each DID belongs to.
type fakeGroups map[syntax.DID][]habitat_syntax.SpaceURI

func (f fakeGroups) MemberSpaces(
	_ context.Context, member syntax.DID,
) ([]habitat_syntax.SpaceURI, error) {
	return f[member], nil
}

// A spaceRelation naming an org.atgrp group's members space as its subject
// shares the space with every member of that group.
func TestStoreCheckUserHasSpaceRoleGrantsAccessViaGroupMembersSpaceRelation(t *testing.T) {
	s, os := newTestStoreWithOpensocial(t)
	ctx := t.Context()
	group := syntax.DID("did:plc:group")
	membersSpace := habitat_syntax.ConstructSpaceURI(
		group, habitat_syntax.AtgrpMembersSpaceType, "self",
	)
	s.opensocial = WithGroups(os, fakeGroups{alice: {membersSpace}})

	space := newSpace(t, s.spaces, docsType, "doc1")
	_, err := s.SetSpaceRoleRelation(
		ctx,
		membersSpace,
		habitat_syntax.SpaceRoleReader,
		space,
		habitat_syntax.SpaceRoleReader,
	)
	require.NoError(t, err)

	ok, err := s.CheckUserHasSpaceRole(ctx, alice, space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.True(t, ok, "a group member reads the space")

	ok, err = s.CheckUserHasSpaceRole(ctx, bob, space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.False(t, ok, "a non-member doesn't")
}
