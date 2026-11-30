package memberspace_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	owner = syntax.DID("did:plc:owner")
	alice = syntax.DID("did:plc:alice")
	bob   = syntax.DID("did:plc:bob")
)

var (
	spaceA = habitat_syntax.ConstructSpaceURI(owner, "com.example.space", "a")
	spaceB = habitat_syntax.ConstructSpaceURI(owner, "com.example.space", "b")
)

func newStore(t *testing.T) *memberspace.Store {
	t.Helper()
	return memberspace.NewStore(db_testutil.NewDB(t, memberspace.Models()))
}

func TestStorePutReplacesAMembersAccess(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()

	_, ok, err := s.GetMember(ctx, spaceA, alice)
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, s.PutMember(ctx, spaceA, alice, memberspace.Member{Read: true, Write: true}))
	got, ok, err := s.GetMember(ctx, spaceA, alice)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, memberspace.Member{Read: true, Write: true}, got)

	// Writing again changes the entry rather than adding one.
	require.NoError(t, s.PutMember(ctx, spaceA, alice, memberspace.Member{Read: true}))
	got, _, err = s.GetMember(ctx, spaceA, alice)
	require.NoError(t, err)
	require.Equal(t, memberspace.Member{Read: true}, got)
	members, err := s.ListMembers(ctx, spaceA)
	require.NoError(t, err)
	require.Len(t, members, 1)
}

func TestStoreKeepsSpacesApart(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutMember(ctx, spaceA, alice, memberspace.Member{Read: true}))
	require.NoError(t, s.PutMember(ctx, spaceB, bob, memberspace.Member{Read: true}))

	members, err := s.ListMembers(ctx, spaceA)
	require.NoError(t, err)
	require.Equal(t, []memberspace.Entry{
		{DID: alice, Member: memberspace.Member{Read: true}},
	}, members)

	require.NoError(t, s.DeleteMember(ctx, spaceA, alice))
	require.NoError(t, s.DeleteMember(ctx, spaceA, alice), "removing a non-member is not an error")
	members, err = s.ListMembers(ctx, spaceA)
	require.NoError(t, err)
	require.Empty(t, members)
	members, err = s.ListMembers(ctx, spaceB)
	require.NoError(t, err)
	require.Len(t, members, 1)
}

func TestStoreAddIfMissingKeepsAnExistingEntry(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutMember(ctx, spaceA, alice, memberspace.Member{Read: true}))
	require.NoError(
		t,
		s.AddMemberIfMissing(ctx, spaceA, alice, memberspace.Member{Read: true, Write: true}),
	)
	require.NoError(
		t,
		s.AddMemberIfMissing(ctx, spaceA, bob, memberspace.Member{Read: true, Write: true}),
	)

	got, _, err := s.GetMember(ctx, spaceA, alice)
	require.NoError(t, err)
	require.Equal(t, memberspace.Member{Read: true}, got)
	got, _, err = s.GetMember(ctx, spaceA, bob)
	require.NoError(t, err)
	require.Equal(t, memberspace.Member{Read: true, Write: true}, got)
}
